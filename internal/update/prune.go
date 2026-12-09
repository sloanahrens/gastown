package update

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
)

// ErrPruneRefused is returned by PlanPrune when an input it cannot decide on
// fails closed: a tag with no name, digest or push time, an installed pair with
// no daemon or polecat digest, a negative newest-tags count, or a keep digest
// that no listed tag has. The plan then lists no deletions.
var ErrPruneRefused = errors.New("the retention plan refuses this input")

// pruneImages are the only image names the planner decides for, in the order
// the plan lists them. Every other name in the listing is ignored, so no tag of
// another app or a Go module package is ever listed.
var pruneImages = [...]string{"gastown-daemon", "gastown-polecat", "gastown-bd"}

const pruneBdImage = "gastown-bd"

// pruneKeepDigestPattern is the form a --keep-digest value must take: the
// sha256 digest a tag's manifest reports, lowercase.
var pruneKeepDigestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// pruneKeepDigestReason is the reason a tag whose digest a keep digest names
// is kept for.
const pruneKeepDigestReason = "named by --keep-digest"

// CheckPruneKeepDigest refuses a --keep-digest value that is not a sha256 digest
// in the form a tag's manifest reports. A caller checks each value before it
// sends a request.
func CheckPruneKeepDigest(digest string) error {
	if !pruneKeepDigestPattern.MatchString(digest) {
		return fmt.Errorf("%w: --keep-digest %q is not sha256: and 64 lowercase hex digits", ErrPruneRefused, digest)
	}
	return nil
}

// PruneTag is one tag of an image in the registry listing. The tag's name is
// the sha12 its build was tagged with. Digest is the manifest the tag points
// at, and PushedAt is when it was pushed.
type PruneTag struct {
	Name     string
	Digest   string
	PushedAt time.Time
}

// PruneInput is the listing the planner decides on. Images maps an image name
// to its tags. Installed and Previous are the digest install's pairs, the
// ImageRecord Current and Previous. Live maps a digest to the <Kind>/<name> of
// a live workload that names it: a tag with one of them is kept as running, and
// a digest no listed tag has is ignored. Green holds the sha12 of every
// green/<sha12> ref. KeepNewest is the number of newest tags kept per image by
// push time. KeepDigests is the set of digests the operator names with
// --keep-digest: a tag with one of them is kept whatever the other rules say,
// and a digest no listed tag has refuses the plan. Bd on either pair may be
// empty, as ImagePair allows.
type PruneInput struct {
	Images      map[string][]PruneTag
	Installed   ImagePair
	Previous    ImagePair
	Live        map[string]string
	Green       map[string]bool
	KeepNewest  int
	KeepDigests map[string]bool
}

// PruneEntry is one tag the plan keeps or deletes, with the reason.
type PruneEntry struct {
	Image  string
	Tag    string
	Digest string
	Reason string
}

// PrunePlan lists the tags to keep and the tags to delete, across the three
// images, each entry with its reason.
type PrunePlan struct {
	Keep   []PruneEntry
	Delete []PruneEntry
}

// PlanPrune decides which tags of the three gastown images to keep and which
// are delete candidates. A tag is kept by the first rule that names it, in this
// order: the digest --keep-digest names, the installed pair's, the previous
// pair's, the bd-image keep when the installed pair names no bd digest, a live
// workload's, a green ref's sha12, one of the newest KeepNewest tags of its
// image. Each pair is matched by the digest part of its recorded reference. A
// tag that shares a digest with a kept tag is kept too, and a live digest no
// listed tag has is ignored. Everything else is a delete candidate. It returns
// ErrPruneRefused, and an empty plan, on any input it cannot decide on.
func PlanPrune(in PruneInput) (PrunePlan, error) {
	if in.KeepNewest < 0 {
		return PrunePlan{}, fmt.Errorf("%w: the newest-tags count is %d", ErrPruneRefused, in.KeepNewest)
	}
	for _, p := range []struct {
		field, digest string
	}{
		{"daemon", in.Installed.Daemon},
		{"polecat", in.Installed.Polecat},
	} {
		if p.digest == "" {
			return PrunePlan{}, fmt.Errorf("%w: the installed pair names no %s digest", ErrPruneRefused, p.field)
		}
	}
	// ImagePair documents Bd as empty for a town with no bd gateway and for a
	// record written before the gateway existed. With that digest unknown, no
	// bd tag can be ruled out as the running gateway, so every bd tag is kept
	// (gt-s3v3ij).
	bdUnknown := in.Installed.Bd == ""

	pinned := map[string]string{}
	for _, d := range []string{in.Installed.Daemon, in.Installed.Polecat, in.Installed.Bd} {
		if dg := pairDigest(d); dg != "" {
			pinned[dg] = "installed pair"
		}
	}
	for _, d := range []string{in.Previous.Daemon, in.Previous.Polecat, in.Previous.Bd} {
		if dg := pairDigest(d); dg != "" {
			if _, ok := pinned[dg]; !ok {
				pinned[dg] = "previous pair"
			}
		}
	}

	type verdict struct {
		image  string
		tag    PruneTag
		rank   int
		total  int
		reason string
	}
	var verdicts []verdict
	matched := map[string]bool{}
	for _, image := range pruneImages {
		tags := slices.Clone(in.Images[image])
		for _, t := range tags {
			if err := checkPruneTag(image, t); err != nil {
				return PrunePlan{}, err
			}
		}
		slices.SortFunc(tags, newestFirst)
		for rank, t := range tags {
			reason := keepReason(image, t, rank, in.KeepNewest, pinned, in.Green, bdUnknown)
			// A running workload takes the tag it names off the delete list,
			// outranking the green refs and the newest-tags rule, but not the
			// pairs install itself holds (gt-xhkc7n).
			if _, isPinned := pinned[t.Digest]; !isPinned {
				if kind, ok := in.Live[t.Digest]; ok {
					reason = "run by " + kind
				}
			}
			if in.KeepDigests[t.Digest] {
				matched[t.Digest] = true
				reason = pruneKeepDigestReason
			}
			verdicts = append(verdicts, verdict{
				image:  image,
				tag:    t,
				rank:   rank,
				total:  len(tags),
				reason: reason,
			})
		}
	}
	for _, d := range slices.Sorted(maps.Keys(in.KeepDigests)) {
		if !matched[d] {
			return PrunePlan{}, fmt.Errorf("%w: --keep-digest %s matches no tag of the three images", ErrPruneRefused, d)
		}
	}

	kept := map[string]bool{}
	for _, v := range verdicts {
		if v.reason != "" {
			kept[v.tag.Digest] = true
		}
	}

	var plan PrunePlan
	for _, v := range verdicts {
		entry := PruneEntry{Image: v.image, Tag: v.tag.Name, Digest: v.tag.Digest, Reason: v.reason}
		switch {
		case v.reason != "":
			plan.Keep = append(plan.Keep, entry)
		case kept[v.tag.Digest]:
			entry.Reason = "shares its digest with a kept tag"
			plan.Keep = append(plan.Keep, entry)
		default:
			entry.Reason = deleteReason(v.tag, v.rank, v.total, in.KeepNewest)
			plan.Delete = append(plan.Delete, entry)
		}
	}
	return plan, nil
}

// pairDigest returns the digest a recorded pair value names: the text after the
// last '@' of a pullable reference, or the value itself when it is a bare
// digest.
func pairDigest(value string) string {
	if i := strings.LastIndexByte(value, '@'); i >= 0 {
		return value[i+1:]
	}
	return value
}

// keepReason names the rule that keeps t, or returns "" when no rule keeps it.
// The pinned digests come first, then the green refs, then the newest tags.
func keepReason(image string, t PruneTag, rank, keepNewest int, pinned map[string]string, green map[string]bool, bdUnknown bool) string {
	if r, ok := pinned[t.Digest]; ok {
		return r
	}
	if image == pruneBdImage && bdUnknown {
		return "the installed pair names no bd digest, so the running bd image cannot be ruled out"
	}
	if green[t.Name] {
		return "green/" + t.Name + " ref"
	}
	if rank < keepNewest {
		return fmt.Sprintf("one of the newest %d tags", keepNewest)
	}
	return ""
}

// deleteReason says why t is a delete candidate, from its own place in the
// image's listing, so every candidate carries its push time and rank.
func deleteReason(t PruneTag, rank, total, keepNewest int) string {
	return fmt.Sprintf("pushed %s, rank %d of %d by push time; not in the installed pair, the previous pair, or a live workload, and not a green ref or covered by the newest-tags rule (keep newest %d)",
		t.PushedAt.UTC().Format(time.RFC3339), rank+1, total, keepNewest)
}

// checkPruneTag refuses a tag the planner cannot rank, match or name.
func checkPruneTag(image string, t PruneTag) error {
	switch {
	case t.Name == "":
		return fmt.Errorf("%w: a %s tag has no name", ErrPruneRefused, image)
	case t.Digest == "":
		return fmt.Errorf("%w: %s tag %q has no digest", ErrPruneRefused, image, t.Name)
	case t.PushedAt.IsZero():
		return fmt.Errorf("%w: %s tag %q has no push time", ErrPruneRefused, image, t.Name)
	}
	return nil
}

// newestFirst orders tags by push time, newest first, then by name, so the
// plan is the same for the same input.
func newestFirst(a, b PruneTag) int {
	if c := b.PushedAt.Compare(a.PushedAt); c != 0 {
		return c
	}
	return cmp.Compare(a.Name, b.Name)
}
