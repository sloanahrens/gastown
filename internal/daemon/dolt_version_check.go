package daemon

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	"github.com/steveyegge/gastown/internal/doltserver"
	"github.com/steveyegge/gastown/internal/templates"
)

// The Dolt image check (gt-goda5m): the town runs the newest stable
// dolthub/dolt-sql-server image, so once an hour the daemon reads the image of
// the town's Dolt container and asks Docker Hub for the newest release. A
// container on an earlier minor than the newest release, or more than one patch
// release behind on the same minor, raises one low attention item that names
// both versions, and the item clears when they match. A running version that
// cannot be read raises one low item that says so. The check never pulls an
// image and never restarts a container.
const (
	// doltImageCheckEvery is how often the check asks: releases are a few a
	// month, so an hourly look is prompt without being a poll.
	doltImageCheckEvery = time.Hour
	// doltImageCheckBudget bounds one check's reads. The check runs on the
	// heartbeat, so a registry that will not answer holds the heartbeat for at
	// most this long, once an hour.
	doltImageCheckBudget = time.Minute
	// doltImageRequestTimeout bounds one registry request.
	doltImageRequestTimeout = 20 * time.Second
	// doltImageTagsURL is Docker Hub's tag listing of the Dolt server image.
	doltImageTagsURL = "https://hub.docker.com/v2/repositories/dolthub/dolt-sql-server/tags"
	// doltImageTagsPageSize is how many tags one page asks for.
	doltImageTagsPageSize = 100
	// doltImageTagsMaxPages bounds the listing. A listing that has not ended by
	// then cannot be known to hold the newest release, so it is an error.
	doltImageTagsMaxPages = 20
	// doltImageTagsMaxBytes bounds one page's body.
	doltImageTagsMaxBytes = 4 << 20
	// doltImageKey is the one item the check holds.
	doltImageKey         = "dolt-image-behind"
	doltImageRegistryKey = "dolt-image-registry-unreadable"
	doltServerPinKey     = "dolt-server-pin"
)

// doltPlainVersion matches a plain major.minor.patch release. A tag with any
// other shape (latest, a release candidate, a commit) is not a release.
var doltPlainVersion = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+)$`)

// doltRunningVersion matches a release as a running image tag or the Dolt
// server may spell it: an optional "v" prefix, a plain major.minor.patch
// release, and an optional suffix after "-" or "+" (a variant tag such as
// 2.7.2-slim); the release is the numbers before the suffix. The registry
// listing keeps the stricter doltPlainVersion, where a suffixed tag is not a
// release.
var doltRunningVersion = regexp.MustCompile(`^[vV]?(\d+)\.(\d+)\.(\d+)(?:[-+][0-9A-Za-z][0-9A-Za-z.+-]*)?$`)

// doltVersion is one plain release: its numbers and the tag they came from.
type doltVersion struct {
	major, minor, patch int
	tag                 string
}

// parseDoltVersion reads tag as a plain release.
func parseDoltVersion(tag string) (doltVersion, bool) {
	return doltVersionFrom(doltPlainVersion, tag)
}

// normalizeDoltVersion reads a running version as a release. An image tag or
// the Dolt server may carry a "v" prefix or a build suffix; the release is the
// major.minor.patch within it.
func normalizeDoltVersion(s string) (doltVersion, bool) {
	return doltVersionFrom(doltRunningVersion, s)
}

// doltVersionFrom reads tag with re, whose first three groups are the release
// numbers and whose tag is kept as given.
func doltVersionFrom(re *regexp.Regexp, tag string) (doltVersion, bool) {
	m := re.FindStringSubmatch(tag)
	if m == nil {
		return doltVersion{}, false
	}
	var nums [3]int
	for i := range nums {
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return doltVersion{}, false
		}
		nums[i] = n
	}
	return doltVersion{major: nums[0], minor: nums[1], patch: nums[2], tag: tag}, true
}

// less reports whether v is an older release than o.
func (v doltVersion) less(o doltVersion) bool {
	if v.major != o.major {
		return v.major < o.major
	}
	if v.minor != o.minor {
		return v.minor < o.minor
	}
	return v.patch < o.patch
}

// doltImageBehind reports whether a container on running is behind newest.
// One patch release is not behind: a release published a moment ago is not a
// lapse. A different minor, or a gap of more than one patch within the same
// minor, is.
func doltImageBehind(running, newest doltVersion) bool {
	if !running.less(newest) {
		return false
	}
	sameLine := running.major == newest.major && running.minor == newest.minor
	return !sameLine || newest.patch-running.patch > 1
}

// newestDoltRelease is the highest plain release among tags. A listing with no
// plain release is an error: nothing to compare against is not a release.
func newestDoltRelease(tags []string) (doltVersion, error) {
	var newest doltVersion
	found := false
	for _, tag := range tags {
		v, ok := parseDoltVersion(tag)
		if !ok {
			continue
		}
		if !found || newest.less(v) {
			newest, found = v, true
		}
	}
	if !found {
		return doltVersion{}, errors.New("the registry listed no plain major.minor.patch tag")
	}
	return newest, nil
}

// doltImageTag is the tag of an image reference: the text after the last colon
// of its last path element, before any digest. A reference with no tag is not
// ok.
func doltImageTag(ref string) (string, bool) {
	if i := strings.Index(ref, "@"); i >= 0 {
		ref = ref[:i]
	}
	last := ref[strings.LastIndex(ref, "/")+1:]
	i := strings.LastIndex(last, ":")
	if i < 0 {
		return "", false
	}
	return last[i+1:], true
}

// doltImageCheck is the Dolt image check's state: the items it holds and when
// it next asks. The items are written on the heartbeat goroutine and read by
// the attention tick, so a mutex guards them; next is touched by run alone.
//
// The fields after item are seams. A nil container, inspect or client, or an
// empty tagsURL, is the production read, and a test replaces it so no test
// starts docker or reaches the registry. serverVersion has no production
// default: the daemon wires it, and a nil one is a failed read.
type doltImageCheck struct {
	mu   sync.Mutex
	item *attention.Item
	next time.Time

	registry *attention.Item
	pinItem  *attention.Item
	// pinned is templates.TownDoltServerVersion; empty makes no comparison.
	pinned string

	// container names the town's Dolt container: "" for a town whose Dolt runs
	// as a host process. Nil reads dolt.external_container.
	container func(townRoot string) (string, error)
	// inspect runs docker. Nil is templates.RunDockerInspect.
	inspect templates.ContainerDocker
	// serverVersion reads the version the town's Dolt server reports, for a
	// daemon whose docker cannot see the container. Nil is an unwired read: the
	// fallback fails without panicking.
	serverVersion func(ctx context.Context) (string, error)
	// tagsURL is the registry's tag listing. "" is Docker Hub's.
	tagsURL string
	// client makes the registry requests. Nil is a client bounded by
	// doltImageRequestTimeout.
	client *http.Client
}

// run makes the check when it is due at now, and does nothing otherwise. It
// reports a failed read through logf, once per run.
//
// A running version that cannot be read raises one item that says so: a check
// that cannot read what it compares is blind, and a blind check must not look
// clean. A failed registry read still leaves the item as it was: a registry that
// does not answer says nothing about whether the image is behind.
//
// The container's image is read with docker first, which is what a daemon on
// the host that runs the container sees. When that read fails (the daemon runs
// in a container, whose docker is its sweep engine, not the host's), the Dolt
// server is asked; the docker error is logged only if that fallback fails too.
func (c *doltImageCheck) run(ctx context.Context, townRoot string, now time.Time, logf func(string, ...any)) {
	if now.Before(c.next) {
		return
	}
	c.next = now.Add(doltImageCheckEvery)
	c.mu.Lock()
	c.registry = nil
	c.pinItem = nil
	c.mu.Unlock()
	container, err := c.containerName(townRoot)
	switch {
	case err != nil:
		logf("dolt image check: reading dolt.external_container: %v", err)
		c.unreadable(err)
		return
	case container == "":
		// A host-process Dolt has no container image to compare.
		c.set(nil)
		return
	}
	running, err := c.runningVersion(ctx, container)
	if err != nil {
		dockerErr := err
		running, err = c.serverRunningVersion(ctx)
		if err != nil {
			readErr := fmt.Errorf("container %s with docker: %v; from the Dolt server: %v", container, dockerErr, err)
			logf("dolt image check: reading the running version: %v", readErr)
			c.unreadable(readErr)
			return
		}
	}
	c.checkPin(running)
	newest, err := c.newestRelease(ctx)
	if err != nil {
		logf("dolt image check: reading the newest release from the registry: %v", err)
		c.unreadableRegistry(err)
		return
	}
	if !doltImageBehind(running, newest) {
		c.set(nil)
		return
	}
	c.set(&attention.Item{
		Key:      doltImageKey,
		Kind:     attention.KindDoltImageBehind,
		Severity: attention.SeverityLow,
		Summary: fmt.Sprintf("the Dolt container %s runs dolt-sql-server %s, and the newest release is %s: pull the newer image before the next Dolt restart",
			container, running.tag, newest.tag),
	})
}

// set replaces the held item; nil clears it.
func (c *doltImageCheck) set(it *attention.Item) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.item = it
}

// unreadable replaces the held item with one that says the running version
// cannot be read, and names err.
func (c *doltImageCheck) unreadable(err error) {
	c.set(&attention.Item{
		Key:      doltImageKey,
		Kind:     attention.KindDoltImageBehind,
		Severity: attention.SeverityLow,
		Summary:  "the Dolt image check cannot read the running version: " + err.Error(),
	})
}

// checkPin holds the pin item when running differs from the pinned release.
// Both sides are parsed releases, so a "v" prefix or suffix is not a
// difference; an unparseable pin is not a match.
func (c *doltImageCheck) checkPin(running doltVersion) {
	pin, ok := normalizeDoltVersion(c.pinned)
	if c.pinned == "" || (ok && !pin.less(running) && !running.less(pin)) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pinItem = &attention.Item{
		Key:      doltServerPinKey,
		Kind:     attention.KindDoltImageBehind,
		Severity: attention.SeverityLow,
		Summary: fmt.Sprintf("the Dolt server runs %s, and TownDoltServerVersion is %s: move TownDoltServerVersion and the image pins to %s",
			running.tag, c.pinned, running.tag),
	}
}

// unreadableRegistry holds the low item that says the newest release cannot be read.
func (c *doltImageCheck) unreadableRegistry(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.registry = &attention.Item{
		Key:      doltImageRegistryKey,
		Kind:     attention.KindDoltImageBehind,
		Severity: attention.SeverityLow,
		Summary:  "the Dolt image check cannot read the newest release: " + err.Error(),
	}
}

// observed is the items the check holds, the held item first.
func (c *doltImageCheck) observed() []attention.Item {
	c.mu.Lock()
	defer c.mu.Unlock()
	var items []attention.Item
	if c.item != nil {
		items = append(items, *c.item)
	}
	if c.registry != nil {
		items = append(items, *c.registry)
	}
	if c.pinItem != nil {
		items = append(items, *c.pinItem)
	}
	return items
}

// containerName is the town's Dolt container, "" when the town runs Dolt as a
// host process. A setting that does not parse is an error.
func (c *doltImageCheck) containerName(townRoot string) (string, error) {
	if c.container != nil {
		return c.container(townRoot)
	}
	return doltserver.DefaultConfig(townRoot).ExternalContainerSetting()
}

// runningVersion is the release the container's image is tagged with. The
// name is passed as one argv element and must not read as a flag.
func (c *doltImageCheck) runningVersion(ctx context.Context, container string) (doltVersion, error) {
	if strings.HasPrefix(container, "-") {
		return doltVersion{}, errors.New("dolt.external_container starts with '-', which docker would read as a flag")
	}
	inspect := c.inspect
	if inspect == nil {
		inspect = templates.RunDockerInspect
	}
	ctx, cancel := context.WithTimeout(ctx, templates.ContainerInspectTimeout)
	defer cancel()
	out, err := inspect(ctx, []string{"docker", "inspect", "-f", "{{.Config.Image}}", container})
	if err != nil {
		return doltVersion{}, err
	}
	tag, ok := doltImageTag(strings.TrimSpace(string(out)))
	if !ok {
		return doltVersion{}, errors.New("the container's image reference carries no tag")
	}
	v, ok := normalizeDoltVersion(tag)
	if !ok {
		return doltVersion{}, errors.New("the container's image is not tagged with a release")
	}
	return v, nil
}

// serverRunningVersion is the release the town's Dolt server reports. A read
// that is not wired, fails, or answers something that is not a release is an
// error, and run reports it as an unreadable running version.
func (c *doltImageCheck) serverRunningVersion(ctx context.Context) (doltVersion, error) {
	read := c.serverVersion
	if read == nil {
		return doltVersion{}, errors.New("the Dolt server read is not wired")
	}
	reported, err := read(ctx)
	if err != nil {
		return doltVersion{}, err
	}
	reported = strings.TrimSpace(reported)
	v, ok := normalizeDoltVersion(reported)
	if !ok {
		return doltVersion{}, fmt.Errorf("the server reported %q, which is not a release", reported)
	}
	return v, nil
}

// doltImageServerTimeout bounds one connect and read of the Dolt server, so a
// wedged server cannot hold the hourly check for its whole budget.
const doltImageServerTimeout = 5 * time.Second

// doltImageOpenDB opens a pool for the image check's server read. Nil is
// sql.Open; a test replaces it so the read's failure paths need no server.
type doltImageOpenDB func(driverName, dsn string) (*sql.DB, error)

// doltServerVersion reads the version the town's Dolt server reports. It
// connects the way the daemon's other Dolt connections do, selecting no
// database: dolt_version() is a server function.
func (d *Daemon) doltServerVersion(ctx context.Context) (string, error) {
	open := d.doltImageDB
	if open == nil {
		open = sql.Open
	}
	db, err := open("mysql", d.doltImageServerDSN())
	if err != nil {
		return "", err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	var version string
	if err := db.QueryRowContext(ctx, "SELECT dolt_version()").Scan(&version); err != nil {
		return "", err
	}
	return version, nil
}

// doltImageServerDSN is the no-database DSN the image check asks for
// dolt_version(), built from the endpoint and credentials the daemon's other
// Dolt connections use.
func (d *Daemon) doltImageServerDSN() string {
	return fmt.Sprintf("%s@tcp(%s)/?timeout=%s&readTimeout=%s&writeTimeout=%s",
		d.doltUserInfo(),
		net.JoinHostPort(d.doltServerHost(), strconv.Itoa(d.doltServerPort())),
		doltImageServerTimeout, doltImageServerTimeout, doltImageServerTimeout)
}

// newestRelease reads every page of the registry's tag listing and returns the
// newest plain release.
func (c *doltImageCheck) newestRelease(ctx context.Context) (doltVersion, error) {
	var tags []string
	for page := 1; ; page++ {
		if page > doltImageTagsMaxPages {
			return doltVersion{}, fmt.Errorf("the tag listing runs past %d pages", doltImageTagsMaxPages)
		}
		p, err := c.tagsPage(ctx, page)
		if err != nil {
			return doltVersion{}, err
		}
		for _, r := range p.Results {
			tags = append(tags, r.Name)
		}
		if p.Next == "" {
			break
		}
	}
	return newestDoltRelease(tags)
}

// doltTagsPage is one page of the registry's tag listing. Next is empty on the
// last page.
type doltTagsPage struct {
	Next    string `json:"next"`
	Results []struct {
		Name string `json:"name"`
	} `json:"results"`
}

// tagsPage reads one page of the tag listing.
func (c *doltImageCheck) tagsPage(ctx context.Context, page int) (doltTagsPage, error) {
	base := c.tagsURL
	if base == "" {
		base = doltImageTagsURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		fmt.Sprintf("%s?page_size=%d&page=%d", base, doltImageTagsPageSize, page), nil)
	if err != nil {
		return doltTagsPage{}, err
	}
	client := c.client
	if client == nil {
		client = &http.Client{Timeout: doltImageRequestTimeout}
	}
	resp, err := client.Do(req)
	if err != nil {
		return doltTagsPage{}, fmt.Errorf("asking the registry for tags: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return doltTagsPage{}, fmt.Errorf("the registry answered %s for the tag listing", resp.Status)
	}
	var p doltTagsPage
	if err := json.NewDecoder(io.LimitReader(resp.Body, doltImageTagsMaxBytes)).Decode(&p); err != nil {
		return doltTagsPage{}, fmt.Errorf("reading the registry's tag listing: %w", err)
	}
	return p, nil
}

// checkDoltImage is the Dolt image check's heartbeat step. It reads the
// container and the registry and never changes either, so it is not a
// lifecycle step: an E-stopped town still gets the report.
func (d *Daemon) checkDoltImage() {
	parent := d.ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, doltImageCheckBudget)
	defer cancel()
	d.doltImage.run(ctx, d.config.TownRoot, d.clk().Now(), d.logger.Printf)
}

// collectDoltImage returns the item the Dolt image check holds.
func (s *attentionSources) collectDoltImage(context.Context) ([]attention.Item, error) {
	if s.doltImage == nil {
		return nil, nil
	}
	return s.doltImage(), nil
}
