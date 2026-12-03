package daemon

// The CI runner's cache trim (gt-gg9hv.57). The forgejo runner runs the CI gate
// jobs inside its dind container, and their caches are named volumes in that
// container's Docker data root. Nothing trimmed those volumes, and a full
// control-VM data disk got the runner evicted with the rest of the node's pods.
//
// The disk_maintenance patrol runs this trim on its own interval
// (ci_cache_trim_interval), in any window and whether or not the town is busy,
// as the shared cache trim does (gt-gg9hv.48). A pass trims the gate runner's
// volumes and then the aux runner's, each runner's volumes due on that runner's
// own schedule keys, so a failure on one runner does not stop the other. Each
// volume in ciCacheVolumes keeps its own interval, so a failure on one volume
// does not move another's cadence (gt-4q3qfb). Each run lists the runner's
// pod once, then execs once per volume that is due, in table order, into the
// pod's dind container. ci-gocache is trimmed by the least-recently-used
// program: the entries older than both ci_cache_max_age and the floor, then
// the oldest above the floor while the volume is over its cap of
// ci_gocache_cap_bytes. A capped volume (ci-npm) gets the age removal only
// while it is over its cap; at or under the cap the script removes nothing.
// ci-gomod is capped the same way, but its entries are whole module directories
// under pkg/mod and never single files: a module with files missing breaks the
// next build. Its script removes a module directory whole, by the directory's
// time, and never touches pkg/mod/cache. Each exec reports the volume's size
// before and after. Nothing outside a table root is named by an exec.
//
// Dry run is the patrol's default, as for every maintenance target: the exec runs
// a script that lists what it would remove and removes nothing.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/steveyegge/gastown/internal/attention"
	agentconfig "github.com/steveyegge/gastown/internal/config"
	"github.com/steveyegge/gastown/internal/diskmaint"
	"github.com/steveyegge/gastown/internal/jobledger"
	"github.com/steveyegge/gastown/internal/polecatimage"
)

const (
	// ciCacheNamespace, ciCacheDeployment, ciCacheContainer and ciCachePodLabel name
	// the runner whose dind container holds the cache.
	// TestCICacheTrimConstantsMatchTheRunnerManifest holds them equal to
	// deploy/k8s/forgejo-runner/testdata/deployment.yaml.
	ciCacheNamespace  = "forgejo"
	ciCacheDeployment = "forgejo-runner"
	ciCacheContainer  = "dind"
	ciCachePodLabel   = "app.kubernetes.io/name=" + ciCacheDeployment

	// ciCacheAuxDeployment is the aux runner's Deployment (gt-juwsv6), the second
	// engine every pass trims after the gate runner, in the same namespace and
	// container.
	ciCacheAuxDeployment = "forgejo-runner-aux"

	// ciCacheDindMount is where the dind container mounts its data claim: the
	// Docker data root the named volumes live under.
	ciCacheDindMount = "/var/lib/docker"

	// The named volumes the trim runs over, as the runner names them
	// (gocacheVolume and npmCacheVolume in deploy/k8s/forgejo-runner/runner.go).
	// TestCICacheTrimConstantsMatchTheRunnerManifest holds them equal to the
	// runner's rendered config.
	ciCacheGocacheVolume = "ci-gocache"
	ciCacheNpmVolume     = "ci-npm"
	ciCacheGomodVolume   = "ci-gomod"

	// ciCacheNpmCapKiB is the size above which the npm cache is trimmed: 1 GiB. It
	// is a constant: no setting names it.
	ciCacheNpmCapKiB = 1 << 20

	// ciCacheGomodCapKiB is the size above which the Go module cache is trimmed:
	// 5 GiB. It is a constant: no setting names it.
	ciCacheGomodCapKiB = 5 << 20

	// ciCacheGoTouchIntervalMinutes is Go's cache mtimeInterval: Go resets a
	// reused entry's mtime at most once an hour, so an entry's mtime can be
	// almost that much older than its last use (cmd/go/internal/cache, cache.go:
	// "may in fact be older by at most an hour").
	ciCacheGoTouchIntervalMinutes = 60

	// ciCacheGateMarginMinutes is the recent use the floor covers beyond the
	// touch interval: a job's file can carry an mtime almost the interval old.
	ciCacheGateMarginMinutes = 15

	// ciCacheLRUFloorMinutes is the youngest a ci-gocache file may be and still
	// be selected by the size cap: a file whose mtime is inside this many
	// minutes is never selected, whatever the cap. The floor is Go's touch
	// interval plus the margin, so no file used within the margin of a trim run
	// is selected: a mtime can lag its last use by almost the whole interval.
	ciCacheLRUFloorMinutes = ciCacheGoTouchIntervalMinutes + ciCacheGateMarginMinutes

	// ciCacheMissingPathExit is the status the script exits with when the volume
	// path is not in the container. kubectl exec passes a remote command's status
	// through, so this is told apart from a failure of kubectl itself.
	ciCacheMissingPathExit = 3

	// ciCacheTrimName names the gate runner's trim and prefixes each volume's
	// schedule key ((ciCacheRunner).trimName, ciCacheVolumeSchedule).
	// It is not a target name, so it cannot collide with one.
	ciCacheTrimName = "ci_cache_trim"

	// ciCacheNoOpKey is the attention item key of ci-gocache's trim that removed
	// no file while the volume stayed over its cap. A capped volume's key is this
	// one with its name after it, and another runner's carries its deployment
	// ((ciCacheRunner).noOpKeyOf).
	ciCacheNoOpKey = "ci-cache-trim-noop"

	// ciCacheTrimOutcomeOK is the job ledger outcome of an apply run that reached
	// a verdict.
	ciCacheTrimOutcomeOK = "ok"

	// ciCacheTrimOutcomeFailed is the job ledger outcome of an apply run whose
	// program, exec or reply failed: it measured nothing, so it carries no stats.
	ciCacheTrimOutcomeFailed = "failed"
)

// ciCacheVolume is one named volume the trim runs over. root is the one path the
// exec reads and removes under: a constant, with no path built from a setting or
// from a reply. capKiB is the size above which the volume is trimmed; 0 means no
// cap, so the age rule alone applies. modules marks a volume whose entries are
// whole module directories under pkg/mod, trimmed by the module programs, not
// single files; such a volume is always capped. lru marks a volume trimmed by
// the least-recently-used program: its cap is no constant in this table but the
// setting ci_gocache_cap_bytes, which the pass copies into the row it runs. npm
// marks a capped file volume whose apply empties the npm index when it removes
// content; its dry run still lists.
type ciCacheVolume struct {
	name    string
	root    string
	capKiB  int64
	modules bool
	lru     bool
	npm     bool
}

// unit names what a volume's trim removes, for its log lines.
func (v ciCacheVolume) unit() string {
	if v.modules {
		return "module directories"
	}
	return "files"
}

// capped reports whether the volume's cap is the table's constant, which its
// no-op item key and dry-run line read. An lru volume's cap is the setting the
// pass copies into the row it runs, and it keeps the key it has always had and
// measures its item against that copy.
func (v ciCacheVolume) capped() bool {
	return v.capKiB > 0 && !v.lru
}

// ciCacheVolumes is the table a pass runs, in order. ci-gomod is last, so the
// order the first two volumes run in is unchanged.
var ciCacheVolumes = []ciCacheVolume{
	{name: ciCacheGocacheVolume, root: ciCacheVolumeRoot(ciCacheGocacheVolume), lru: true},
	{name: ciCacheNpmVolume, root: ciCacheVolumeRoot(ciCacheNpmVolume), capKiB: ciCacheNpmCapKiB, npm: true},
	{name: ciCacheGomodVolume, root: ciCacheVolumeRoot(ciCacheGomodVolume), capKiB: ciCacheGomodCapKiB, modules: true},
}

// ciCacheVolumeRoot is the data path of the named volume in the dind container's
// Docker data root.
func ciCacheVolumeRoot(name string) string {
	return ciCacheDindMount + "/volumes/" + name + "/_data"
}

// ciCacheVolumeSchedule is the gate runner's schedule key for v. A pass keys its
// volumes by the runner it runs over ((ciCacheRunner).volumeSchedule).
func ciCacheVolumeSchedule(v ciCacheVolume) string {
	return ciCacheGateRunner.volumeSchedule(v)
}

// ciCacheDueVolumes returns the volumes r's trim has due at now, in table order.
func (d *Daemon) ciCacheDueVolumes(r ciCacheRunner, now time.Time, every time.Duration) []ciCacheVolume {
	var due []ciCacheVolume
	for _, v := range ciCacheVolumes {
		if d.diskMaintSchedule.trimDue(r.volumeSchedule(v), now, every) {
			due = append(due, v)
		}
	}
	return due
}

// ciCacheAnyDue reports whether any runner's trim has a volume due at now: a
// volume due on one runner's own schedule dispatches the pass without the other.
func (d *Daemon) ciCacheAnyDue(now time.Time, every time.Duration) bool {
	for _, r := range ciCacheRunners {
		if len(d.ciCacheDueVolumes(r, now, every)) > 0 {
			return true
		}
	}
	return false
}

// ciCacheFailDue concludes each volume in due as a failed run of r: the volume's
// next attempt is its normal cadence, a full interval after concluded, and its failure
// raises one attention item keyed to that volume, carrying why (gt-76cz9d, gt-x7hl2a).
func (d *Daemon) ciCacheFailDue(ctx context.Context, r ciCacheRunner, due []ciCacheVolume, concluded time.Time, every time.Duration, why string) {
	for _, v := range due {
		d.diskMaintConclude(ctx, r.volumeSchedule(v), "CI cache trim"+r.trimTag()+" of "+v.name, false, concluded, every, why)
	}
}

// ciCacheRunner is one forgejo runner whose dind container holds the caches: the
// namespace and Deployment its pods run in, and the container the exec goes into.
// TestCICacheTrimRunnersMatchTheirRenders holds each entry to its render.
type ciCacheRunner struct {
	namespace  string
	deployment string
	container  string
}

// ciCacheGateRunner is the gate runner, the one every pass runs over.
var ciCacheGateRunner = ciCacheRunner{namespace: ciCacheNamespace, deployment: ciCacheDeployment, container: ciCacheContainer}

// ciCacheAuxRunner is the aux runner (gt-juwsv6), the second engine the pass
// trims after the gate runner.
var ciCacheAuxRunner = ciCacheRunner{namespace: ciCacheNamespace, deployment: ciCacheAuxDeployment, container: ciCacheContainer}

// ciCacheRunners are the runners one pass trims, in order: the gate runner
// first, so its calls and keys are the ones they have always been, then the aux
// runner. Within the pass each runner's volumes are due on that runner's own
// schedule keys, so a failure on one runner never moves the other's cadence.
var ciCacheRunners = []ciCacheRunner{ciCacheGateRunner, ciCacheAuxRunner}

// podLabel selects the runner's pods by the app.kubernetes.io/name label its
// Deployment stamps on them.
func (r ciCacheRunner) podLabel() string {
	return "app.kubernetes.io/name=" + r.deployment
}

// trimName is the schedule key stem, the job ledger name and the attention key
// stem of r's cache trim. The gate runner's is ciCacheTrimName; the aux runner's
// carries its deployment, so one runner's last run is never another's.
func (r ciCacheRunner) trimName() string {
	if r == ciCacheGateRunner {
		return ciCacheTrimName
	}
	return ciCacheTrimName + "-" + r.deployment
}

// trimTag names r's cache trim in its log lines and attention labels. The gate
// runner's is empty, so its lines are unchanged.
func (r ciCacheRunner) trimTag() string {
	if r == ciCacheGateRunner {
		return ""
	}
	return " (" + r.deployment + ")"
}

// volumeSchedule is the schedule key v's last verdict is kept under for r.
// Each volume has its own, so one volume's failure does not move another
// volume's cadence (gt-4q3qfb), and each runner's are its own.
func (r ciCacheRunner) volumeSchedule(v ciCacheVolume) string {
	return r.trimName() + "/" + v.name
}

// noOpKeyOf is the attention item key of v's no-op reading on r. ci-gocache keeps
// the key it has always had; a capped volume names itself; and a runner other than
// the gate carries its deployment, so one runner's item is never another's.
func (r ciCacheRunner) noOpKeyOf(v ciCacheVolume) string {
	key := ciCacheNoOpKey
	if r != ciCacheGateRunner {
		key += "-" + r.deployment
	}
	if !v.capped() {
		return key
	}
	return key + "-" + v.name
}

// ciCacheExecTarget is the cluster, the runner and the runner pod a pass's execs
// go to.
type ciCacheExecTarget struct {
	runner      ciCacheRunner
	kubeconfig  string
	kubeContext string
	pod         string
}

// ciCacheListScript is the dry run's program: it lists the files the apply would
// remove and removes nothing. Its arguments are the volume root and the age in
// minutes, passed as argv data. Only files inside a subdirectory of the root are
// candidates, so the root's own files (Go's trim.txt bookkeeping) are left to Go.
const ciCacheListScript = `set -eu
root=$1; age=$2
[ -d "$root" ] || { echo "volume path not found" >&2; exit 3; }
list=$(mktemp)
trap 'rm -f "$list"' EXIT
before=$(du -sk "$root" | cut -f1)
find "$root" -mindepth 2 -type f -mmin +"$age" -print > "$list"
removed=$(wc -l < "$list" | tr -d ' ')
echo "before_kib=$before"
echo "removed=$removed"
echo "after_kib=$before"
`

// ciCacheRmEmptied removes the directories a removal emptied, from the file
// list named by $emptied: each removed file's parent, then its parent's parent,
// while the directory is below the top level and rmdir finds it empty. It never
// walks the cache for empty directories, so a directory a concurrent Go build
// has made and not yet written into is not its to remove (gt-m01xle).
const ciCacheRmEmptied = `while IFS= read -r f; do
d=${f%/*}
while :; do
case "${d#"$root"/}" in */*) ;; *) break;; esac
rmdir "$d" 2>/dev/null || break
d=${d%/*}
done
done < "$emptied"
`

// ciCacheAgeRemoval is the removal both apply programs share. It reads root and
// age, and before, the size before the removal, which the program that includes
// it sets: it removes the files past the age, then the empty directories the
// removal left below the top level, and leaves the count in removed.
// The top level's own directories are the cache's 256 two-hex-digit shards,
// which Go creates once and does not recreate: removing an emptied one loses
// every write that hashes into it (gt-qaqvf4).
const ciCacheAgeRemoval = `list=$(mktemp)
trap 'rm -f "$list"' EXIT
find "$root" -mindepth 2 -type f -mmin +"$age" -print -delete > "$list"
emptied=$list
` + ciCacheRmEmptied + `find "$root" -mindepth 2 -type d -empty -mmin +"$age" -delete
removed=$(wc -l < "$list" | tr -d ' ')
`

// ciCacheTrimReport prints the three lines the daemon's parser reads after a
// removal, with after_kib read once every step is done.
const ciCacheTrimReport = `after=$(du -sk "$root" | cut -f1)
echo "before_kib=$before"
echo "removed=$removed"
echo "after_kib=$after"
`

// ciCacheTrimScript is the apply's program for an uncapped volume: the size
// before, then the age rule's removal. Its arguments are the volume root and the
// age in minutes.
const ciCacheTrimScript = `set -eu
root=$1; age=$2
[ -d "$root" ] || { echo "volume path not found" >&2; exit 3; }
before=$(du -sk "$root" | cut -f1)
` + ciCacheAgeRemoval + ciCacheTrimReport

// ciCacheCappedTrimScript is the capped volume's apply program. Its arguments are
// the volume root, the age in minutes and the cap in KiB. At or under the cap it
// removes nothing and reports the size as before and after; over the cap it runs
// the age rule's removal, and reports the same three lines.
const ciCacheCappedTrimScript = `set -eu
root=$1; age=$2; cap=$3
[ -d "$root" ] || { echo "volume path not found" >&2; exit 3; }
before=$(du -sk "$root" | cut -f1)
if [ "$before" -le "$cap" ]; then
echo "before_kib=$before"
echo "removed=0"
echo "after_kib=$before"
exit 0
fi
` + ciCacheAgeRemoval + ciCacheTrimReport

// ciCacheNpmTrimScript is the ci-npm apply program (gt-6ap3x1): the capped
// program's arguments and at-or-under-cap exit, then over the cap the age
// removal, and when that removal deleted a file under _cacache/content-v2,
// everything under _cacache/index-v5 in the same pass, decided from the removal's
// own list; the index directory stays. npm then refetches on a missing index
// entry, a cold miss, never a stale entry naming content the pass deleted. The
// count includes the index files. The ci-npm row selects it for the apply; the
// dry run keeps the list script.
const ciCacheNpmTrimScript = `set -eu
root=$1; age=$2; cap=$3
[ -d "$root" ] || { echo "volume path not found" >&2; exit 3; }
before=$(du -sk "$root" | cut -f1)
if [ "$before" -le "$cap" ]; then
echo "before_kib=$before"
echo "removed=0"
echo "after_kib=$before"
exit 0
fi
` + ciCacheAgeRemoval + `if [ -d "$root/_cacache/index-v5" ] && grep -qF -- "$root/_cacache/content-v2/" "$list"; then
index_files=$(find "$root/_cacache/index-v5" -mindepth 1 -type f -print | wc -l | tr -d ' ')
find "$root/_cacache/index-v5" -mindepth 1 -delete
removed=$((removed + index_files))
fi
` + ciCacheTrimReport

// ciCacheLRUTrimScript is the ci-gocache program: every file below the top level
// past the age, then, while the selection still leaves the volume over its cap,
// the files after them in mtime order, oldest first, until their sizes cover the
// excess over the cap. Its arguments are argv data: the mode, the volume root,
// the age in minutes, the cap in KiB and the floor in minutes. It has two modes.
// list removes nothing: it prints one line per selected file and then the three
// lines the other programs print, with the size after equal to the size before.
// apply removes the files list selects that are still past the floor when it
// removes them, passing their names NUL-separated to rm, then removes the empty
// directories the removal left below the top level (gt-5y4cmu), as the age rule
// does, and prints only those three lines, removed= counting the files it removed
// and the size after read again once both steps are done. Both modes print one
// line more, young_kib: before_kib less the 4 KiB-rounded sizes of the files the
// listing holds, never below 0, which is the bytes used inside the floor. Because
// before_kib is du's whole-volume figure, directory blocks included, young_kib is
// an upper estimate; on a filesystem whose du reports compressed file blocks as
// less than the rounding, the subtraction can go negative and the line reads 0.
// The top level's 256
// two-hex-digit shard directories stay, empty or not: Go creates them once and
// does not recreate them, so removing one loses every write that hashes into it
// (gt-qaqvf4). Go touches a cache file's mtime when it uses it, so the oldest
// mtime is the least recently used.
//
// It takes exactly those five arguments and refuses any other count with exit 2
// before it reads one: an unset $5 would otherwise end the shell with a status
// that differs by shell, 2 in dash and 1 in bash and busybox ash.
//
// The program lists once and sorts once. The floor is the one bound of the
// listing (find -mmin +floor), so a file younger than the floor is not in the
// list and nothing after it can select one, whatever the cap or the age. The
// list is sorted once by mtime, oldest first, and read once to select: a file is
// selected while it is past the age or the sizes taken so far are below the
// excess, and the read stops at the first file that is neither, so the order is
// the sort's and nothing past the file that covers the excess is selected.
// young_kib sums that same listing once more, in full, walking no path again. A
// size is the file's bytes rounded up to a 4 KiB block, as du counts a cache
// file. The
// mtime and size come from stat in the form the host has (GNU and busybox -c,
// BSD -f). Every line the program reads is one path, so the listing leaves out
// any path that holds a newline (find -path with a newline pattern): such a path
// is never selected, rather than read as a fragment of one. The three numbers it
// is given are used in shell arithmetic, so it refuses anything but digits with
// exit 2 before it computes with them; ciCacheLRUArgv builds them from integers.
//
// A selected file's age is only as good as the moment the listing was taken: Go
// touches a cache file when it uses it, so a gate that reads one between the
// listing and the removal would have what it just wrote thrown away. The apply
// therefore reads each selected file's age again, at removal, with the same
// floor predicate (find -mmin +floor), and removes only the files still past it
// (gt-s6vs9e). That second read covers the selected files alone, never a walk of
// the cache. A selected path that is gone by then is skipped, as rm -f would
// have ignored it; a recheck that cannot read a selected file ends the program
// under set -e, so a volume run that cannot re-read the floor fails rather than
// reporting a smaller trim. The window between the recheck and rm is narrowed,
// not closed.
//
// Why this is shell and not Go: it runs inside the runner's dind container
// through the same exec as ciCacheTrimScript, which is shell for that reason and
// is this one's precedent, and the container holds no gt binary to run Go in. Its
// behavior is tested, not trusted: the integration tier runs it through the real
// sh, stat and find (ci_cache_trim_scripts_integration_test.go), and the Go that
// builds its arguments is a unit test.
const ciCacheLRUTrimScript = `set -eu
[ "$#" -eq 5 ] || { echo "the program takes five arguments" >&2; exit 2; }
mode=$1; root=$2; age=$3; cap=$4; floor=$5
case "$mode" in list|apply) ;; *) echo "the mode $mode is not this program's: only list and apply" >&2; exit 2;; esac
[ -d "$root" ] || { echo "volume path not found" >&2; exit 3; }
for n in "$age" "$cap" "$floor"; do
case "$n" in ''|*[!0-9]*) echo "the age, the cap and the floor are whole numbers, not $n" >&2; exit 2;; esac
done
if [ "$age" -lt "$floor" ]; then age=$floor; fi
nlpath=$(printf '*\n*')
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
before=$(du -sk "$root" | cut -f1)
if stat -c %Y "$root" > /dev/null 2>&1; then
find "$root" -mindepth 2 -type f -mmin +"$floor" ! -path "$nlpath" -exec stat -c '%Y %s %n' {} + > "$tmp/files"
else
find "$root" -mindepth 2 -type f -mmin +"$floor" ! -path "$nlpath" -exec stat -f '%m %z %N' {} + > "$tmp/files"
fi
sort -n "$tmp/files" > "$tmp/sorted"
old=$(awk 'NF >= 3 { n += int(($2 + 4095) / 4096) * 4 } END { print n + 0 }' "$tmp/files")
young=$((before - old))
if [ "$young" -lt 0 ]; then young=0; fi
awk -v now="$(date +%s)" -v age="$age" -v excess="$((before - cap))" '
NF >= 3 {
if (taken >= excess && now - $1 <= age * 60) exit
p = $0; sub(/^[0-9]+ [0-9]+ /, "", p)
print p
taken += int(($2 + 4095) / 4096) * 4
}' "$tmp/sorted" > "$tmp/selected"
removed=$(wc -l < "$tmp/selected" | tr -d ' ')
if [ "$mode" = list ]; then
cat "$tmp/selected"
after=$before
else
if [ "$removed" -gt 0 ]; then
while IFS= read -r p; do
[ -e "$p" ] || continue
find "$p" -maxdepth 0 -type f -mmin +"$floor" -print
done < "$tmp/selected" > "$tmp/again"
removed=$(wc -l < "$tmp/again" | tr -d ' ')
if [ "$removed" -gt 0 ]; then tr '\n' '\000' < "$tmp/again" | xargs -0 rm -f; fi
emptied=$tmp/again
` + ciCacheRmEmptied + `fi
find "$root" -mindepth 2 -type d -empty -mmin +"$floor" -delete
after=$(du -sk "$root" | cut -f1)
fi
echo "before_kib=$before"
echo "removed=$removed"
echo "after_kib=$after"
echo "young_kib=$young"
`

// ciCacheRootIsVolumeRoot reports whether root is exactly a volume's data path
// under the dind data root: <dind>/volumes/<name>/_data, with name plain. The
// program's find reads and, in apply mode, removes under root, so no other path
// is accepted: a root of / or of the dind data root would remove files from
// everywhere below it (gt-vbtu0m).
func ciCacheRootIsVolumeRoot(root string) bool {
	prefix := ciCacheDindMount + "/volumes/"
	suffix := "/_data"
	// The length guard comes before slicing: a root like <dind>/volumes/_data
	// has the prefix and the suffix overlapping at the slash, so the name's end
	// would fall before its start.
	if !strings.HasPrefix(root, prefix) || !strings.HasSuffix(root, suffix) ||
		len(root) < len(prefix)+len(suffix) {
		return false
	}
	name := root[len(prefix) : len(root)-len(suffix)]
	// A volume name is letters, digits, '.', '_' and '-', and not dots alone.
	// The check is on the whole name, so no slash, newline or space gets in.
	if strings.Trim(name, ".") == "" || strings.Contains(name, "..") {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

// ciCacheLRUArgv is the argv the LRU program runs with: sh -c, the script and
// its arguments (the mode, the root, the age in minutes, the cap in KiB and the
// floor in minutes), the numbers formatted from integers so the script's shell
// arithmetic can only ever read digits. A negative number, a mode the program
// does not have and a root that is not a volume's own data path are refused,
// never passed on.
func ciCacheLRUArgv(mode, root string, ageMin, capKiB, floorMin int64) ([]string, error) {
	if mode != "list" && mode != agentconfig.DiskMaintenanceModeApply {
		return nil, fmt.Errorf("the LRU program has no mode %q: only list and apply", mode)
	}
	for name, n := range map[string]int64{"age": ageMin, "cap": capKiB, "floor": floorMin} {
		if n < 0 {
			return nil, fmt.Errorf("the LRU program's %s is %d: a negative number is refused", name, n)
		}
	}
	if !ciCacheRootIsVolumeRoot(root) {
		return nil, fmt.Errorf("the LRU program's root %q is not a volume root: it must be %s/volumes/<name>/_data with a plain volume name",
			root, ciCacheDindMount)
	}
	return []string{"-c", ciCacheLRUTrimScript, "ci-cache-trim", mode, root,
		strconv.FormatInt(ageMin, 10), strconv.FormatInt(capKiB, 10), strconv.FormatInt(floorMin, 10)}, nil
}

// ciCacheModuleOpen opens both module programs. Their arguments are the volume
// root, the age in minutes and the cap in KiB. The module path is the constant
// pkg/mod under the root, and the program refuses a root or module path that is
// not there. At or under the cap it reports the size and stops, as the capped
// script does: the walk below runs only over the cap.
const ciCacheModuleOpen = `set -eu
root=$1; age=$2; cap=$3
mod="$root/pkg/mod"
[ -d "$mod" ] || { echo "volume path not found" >&2; exit 3; }
before=$(du -sk "$root" | cut -f1)
if [ "$before" -le "$cap" ]; then
echo "before_kib=$before"
echo "removed=0"
echo "after_kib=$before"
exit 0
fi
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cd "$mod"
`

// ciCacheModuleFind is the walk both module programs share, run from pkg/mod. It
// prunes ./cache before anything is matched, so the download cache is never
// walked. A directory named '*@*' is a module: the walk prunes it whether or not
// it is old, so nothing inside a module is a candidate, and it prints only an old
// one. The walk stops eight levels below pkg/mod. Its list is NUL-terminated, so a
// directory name with a newline in it is still one entry.
const ciCacheModuleFind = `find . -maxdepth 8 -path ./cache -prune -o -type d -name '*@*' -prune -a -mmin +"$age" -print0`

// ciCacheModuleListScript is the module volume's dry run: it lists the module
// directories the apply would remove and removes nothing.
const ciCacheModuleListScript = ciCacheModuleOpen + ciCacheModuleFind + ` > "$tmp/list"
removed=$(tr -cd '\000' < "$tmp/list" | wc -c | tr -d ' ')
echo "before_kib=$before"
echo "removed=$removed"
echo "after_kib=$before"
`

// ciCacheModuleTrimScript is the module volume's apply program: over the cap it
// removes each old module directory whole, with rm -rf, and reports the number
// of directories it removed. A removed module is re-extracted from the download
// cache (pkg/mod/cache) on its next use, so removing it whole costs a re-extract
// and nothing else; removing one of its files would leave a module that breaks
// the next build. That is why the age is the module directory's own time and not
// its files': the directory's time is when a build last extracted into it. It is
// shell because the program runs under sh -c in the dind container, which has
// no gt binary.
const ciCacheModuleTrimScript = ciCacheModuleOpen + ciCacheModuleFind + ` > "$tmp/list"
removed=$(tr -cd '\000' < "$tmp/list" | wc -c | tr -d ' ')
if [ "$removed" -gt 0 ]; then xargs -0 rm -rf < "$tmp/list"; fi
after=$(du -sk "$root" | cut -f1)
echo "before_kib=$before"
echo "removed=$removed"
echo "after_kib=$after"
`

// errCICacheTrimNoContext is the refusal for a runner that names no control
// cluster context: the trim cannot say which cluster to exec into.
var errCICacheTrimNoContext = errors.New("patrols.tier_sweep.runner.context names no control cluster: the runner must be the kubernetes backend with a context")

// errCICacheTrimNotRunning is the failed run for a runner with no pod whose dind
// container is running: there is no cache to trim in a container that is not up.
var errCICacheTrimNotRunning = fmt.Errorf("the %s container of %s is not running in %s", ciCacheContainer, ciCacheDeployment, ciCacheNamespace)

// ciCacheNotRunningError is that failure for a named runner. It unwraps to
// errCICacheTrimNotRunning, so a caller tells it from a lookup failure, and its
// text names the runner it looked in.
type ciCacheNotRunningError struct{ runner ciCacheRunner }

func (e ciCacheNotRunningError) Error() string {
	return fmt.Sprintf("the %s container of %s is not running in %s", e.runner.container, e.runner.deployment, e.runner.namespace)
}

func (e ciCacheNotRunningError) Unwrap() error { return errCICacheTrimNotRunning }

// ciCacheTrimReply is the figures a run's script reports: the volume's size
// before and after in KiB, and the files it removed or, in a dry run, would
// remove. The LRU program alone also reports youngKiB, the bytes inside its age
// floor; youngReported tells that figure from the zero an unreported one leaves.
type ciCacheTrimReply struct {
	beforeKiB     int64
	removed       int64
	afterKiB      int64
	youngKiB      int64
	youngReported bool
}

// parseCICacheTrimReply reads the script's reply: the three key=value lines in
// order, and the young_kib line the LRU program appends after them. Any other
// output is an error: a reply read as zero figures would read as a trim that
// removed nothing from an empty volume.
func parseCICacheTrimReply(out []byte) (ciCacheTrimReply, error) {
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if len(lines) != 3 && len(lines) != 4 {
		return ciCacheTrimReply{}, fmt.Errorf("the reply has %d line(s), want three or four", len(lines))
	}
	var values [3]int64
	for i, key := range []string{"before_kib", "removed", "after_kib"} {
		k, v, ok := strings.Cut(lines[i], "=")
		if !ok || k != key {
			return ciCacheTrimReply{}, fmt.Errorf("the reply's line %d is not %s=N", i+1, key)
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			return ciCacheTrimReply{}, fmt.Errorf("the reply's %s is not a whole number", key)
		}
		values[i] = n
	}
	reply := ciCacheTrimReply{beforeKiB: values[0], removed: values[1], afterKiB: values[2]}
	if len(lines) == 4 {
		k, v, ok := strings.Cut(lines[3], "=")
		if !ok || k != "young_kib" {
			return ciCacheTrimReply{}, errors.New("the reply's fourth line is not young_kib=N")
		}
		young, err := strconv.ParseInt(v, 10, 64)
		if err != nil || young < 0 {
			return ciCacheTrimReply{}, errors.New("the reply's young_kib is not a whole number")
		}
		reply.youngKiB, reply.youngReported = young, true
	}
	return reply, nil
}

// The rules a selection reply's line can break. The refusals are typed so the
// caller reads the rule from a field, not from the text, which names no path.
const (
	ciCacheSelectionRuleEmpty       = "empty"
	ciCacheSelectionRuleNotAbsolute = "absolute"
	ciCacheSelectionRuleNotClean    = "clean"
	ciCacheSelectionRuleOutsideRoot = "inside the root"
	ciCacheSelectionRuleCount       = "file count"
	ciCacheSelectionRuleShape       = "reply shape"
)

// ciCacheSelectionError refuses a line of the list program's reply. Line is the
// 1-based line in the reply and Rule is one of the ciCacheSelectionRule
// constants. For a count refusal Line is the first figure line, where the file
// lines should have ended. The text never carries the line's content.
type ciCacheSelectionError struct {
	Line int
	Rule string
}

func (e *ciCacheSelectionError) Error() string {
	return fmt.Sprintf("the selection reply fails its %s check at line %d", e.Rule, e.Line)
}

// parseCICacheTrimSelection reads the list program's reply: one line per selected
// file, then the figures parseCICacheTrimReply reads. A file line must be a
// clean absolute path strictly inside root, never root itself or a sibling whose
// name merely begins with root's, and there must be one per removed file. An
// unclean path is refused rather than cleaned, because the remover applies the
// raw line. No file name reaches the error: a refusal names its rule and line,
// which is what the caller reports without logging a path.
func parseCICacheTrimSelection(out []byte, root string) (ciCacheTrimReply, error) {
	if root == "" {
		return ciCacheTrimReply{}, errors.New("the selection needs a volume root: every file line is checked against it")
	}
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	// A file line is an absolute path, so it never begins with the young_kib key:
	// the last line names how many lines the figures are.
	figures := 3
	if strings.HasPrefix(lines[len(lines)-1], "young_kib=") {
		figures = 4
	}
	if len(lines) < figures {
		return ciCacheTrimReply{}, &ciCacheSelectionError{Line: len(lines) + 1, Rule: ciCacheSelectionRuleShape}
	}
	reply, err := parseCICacheTrimReply([]byte(strings.Join(lines[len(lines)-figures:], "\n")))
	if err != nil {
		shape := &ciCacheSelectionError{Line: len(lines) - figures + 1, Rule: ciCacheSelectionRuleShape}
		return ciCacheTrimReply{}, fmt.Errorf("%w: %v", shape, err)
	}
	cleanRoot := filepath.Clean(root)
	files := lines[:len(lines)-figures]
	for i, line := range files {
		switch {
		case line == "":
			return ciCacheTrimReply{}, &ciCacheSelectionError{Line: i + 1, Rule: ciCacheSelectionRuleEmpty}
		case !filepath.IsAbs(line):
			return ciCacheTrimReply{}, &ciCacheSelectionError{Line: i + 1, Rule: ciCacheSelectionRuleNotAbsolute}
		case filepath.Clean(line) != line:
			return ciCacheTrimReply{}, &ciCacheSelectionError{Line: i + 1, Rule: ciCacheSelectionRuleNotClean}
		case !strings.HasPrefix(line, cleanRoot+"/"):
			return ciCacheTrimReply{}, &ciCacheSelectionError{Line: i + 1, Rule: ciCacheSelectionRuleOutsideRoot}
		}
	}
	if int64(len(files)) != reply.removed {
		return ciCacheTrimReply{}, &ciCacheSelectionError{Line: len(files) + 1, Rule: ciCacheSelectionRuleCount}
	}
	return reply, nil
}

// ciCacheTrimSettings reads the CI trim's three settings from the patrol's
// block, returning the default for each one that is empty. The last is the
// ci-gocache cap in bytes. A value the patrol cannot act on is an error naming
// its key.
func ciCacheTrimSettings(cfg *DaemonPatrolConfig) (time.Duration, time.Duration, int64, error) {
	var settings agentconfig.DiskMaintenanceConfig
	if c := diskMaintenanceSettings(cfg); c != nil {
		settings = *c
	}
	every, err := settings.CICacheTrimEvery()
	if err != nil {
		return 0, 0, 0, err
	}
	age, err := settings.CICacheMaxAgeDuration()
	if err != nil {
		return 0, 0, 0, err
	}
	gocacheCap, err := settings.CIGocacheCapLimit()
	if err != nil {
		return 0, 0, 0, err
	}
	return every, age, gocacheCap, nil
}

// ciCacheTrimContext is the kubectl context of the control cluster the runner
// lives on: tier_sweep.runner.context, which a kubernetes sweep runs on. The
// second result is false when the town runs no kubernetes runner, so there is no
// control cluster and the trim is not configured. A kubernetes runner with a
// context that is empty, or that leads with a dash (the context reaches kubectl's
// argv), is refused rather than guessed at.
func ciCacheTrimContext(cfg *DaemonPatrolConfig) (string, bool, error) {
	runner := tierSweepRunnerConfig(cfg)
	if runner == nil || runner.Backend != agentconfig.TierSweepRunnerKubernetes {
		return "", false, nil
	}
	if runner.Context == "" || strings.HasPrefix(runner.Context, "-") {
		return "", true, errCICacheTrimNoContext
	}
	return runner.Context, true, nil
}

// ciCacheAgeText names an age the way the setting reads: "12h" for whole hours,
// "90m" for whole minutes.
func ciCacheAgeText(age time.Duration) string {
	if age%time.Hour == 0 {
		return fmt.Sprintf("%dh", int64(age/time.Hour))
	}
	return fmt.Sprintf("%dm", int64(age/time.Minute))
}

// ciCacheTrimTick is the CI trim's own tick. It runs before the quiet guard and
// on its own interval, so a busy town dispatches it as the shared cache trim is
// dispatched (gt-gg9hv.48). Its single-flight guard keeps one pass in flight, and
// the pass re-reads the due check when it starts. A setting the patrol cannot act
// on is refused once and runs nothing.
func (d *Daemon) runCICacheTrimTick() {
	pc := d.patrol()
	s := d.diskMaintenanceSeams()
	now := s.now()
	// A town with no kubernetes runner has no control cluster to trim, so the
	// trim is not configured here and says nothing.
	if _, configured, _ := ciCacheTrimContext(pc); !configured {
		return
	}
	every, _, _, err := ciCacheTrimSettings(pc)
	if err != nil {
		d.refuseDiskMaintenance(err)
		return
	}
	// A due volume on any runner dispatches the pass; the pass then trims each
	// runner's volumes that are due under that runner's own schedule keys, so an
	// aux volume due alone is trimmed without waiting for a gate volume.
	if !d.ciCacheAnyDue(now, every) {
		return
	}
	mode, err := diskMaintenanceMode(pc)
	if err != nil {
		d.refuseDiskMaintenance(err)
		return
	}
	if !d.ciCacheTrimRunning.CompareAndSwap(false, true) {
		return // a pass is still running
	}
	s.dispatch(func() {
		defer d.ciCacheTrimRunning.Store(false)
		d.runCICacheTrimPass(mode)
	})
}

// runCICacheTrimPass is the pass the tick dispatches: the gate runner's volumes
// first, then the aux runner's. ciCacheTrim reads each volume's due check again
// when it starts: a run that concluded after the tick's decision has spent the
// interval, so the trim must not run a second time in it. A failure on one
// runner is reported under that runner and does not stop the other.
func (d *Daemon) runCICacheTrimPass(mode string) {
	ctx, cancel := d.diskMaintenanceContext()
	defer cancel()
	if _, _, _, err := ciCacheTrimSettings(d.patrol()); err != nil {
		d.refuseDiskMaintenance(err)
		return
	}
	for _, r := range ciCacheRunners {
		d.ciCacheTrim(ctx, mode, r)
	}
}

// ciCacheTrim runs one pass over the volumes of runner r that are due and reports
// whether every one of them reached a verdict. The runner's pod is listed once;
// each due volume then gets its own exec, in table order, so a failure on one volume is
// logged under that volume and does not stop the next. A volume's verdict is
// kept under its own schedule key, so a failed volume's next attempt is its own
// full interval and its failure raises one item under that volume's key. A run
// that removed files, or found nothing to remove, is a verdict. A volume whose
// exec or reply failed is a failed run that says why and removes nothing: a
// missing path or a stopped container is never read as a volume with nothing to
// trim.
func (d *Daemon) ciCacheTrim(ctx context.Context, mode string, runner ciCacheRunner) bool {
	pc := d.patrol()
	s := d.diskMaintenanceSeams()
	tag := runner.trimTag()
	every, maxAge, gocacheCap, err := ciCacheTrimSettings(pc)
	if err != nil {
		d.ciCacheTrimLogf("settings"+tag, "disk_maintenance: ci cache trim"+tag+": %v; nothing trimmed", err)
		return false
	}
	due := d.ciCacheDueVolumes(runner, s.now(), every)
	if len(due) == 0 {
		return true
	}
	kubeContext, _, err := ciCacheTrimContext(pc)
	if err != nil {
		d.ciCacheTrimLogf("context"+tag, "disk_maintenance: ci cache trim"+tag+": %v; nothing trimmed", err)
		d.ciCacheFailDue(ctx, runner, due, s.now(), every, err.Error())
		return false
	}
	kubeconfig := diskMaintKubeconfig(d.config.TownRoot, s.getenv)
	pod, err := d.ciCacheTrimPod(ctx, runner, kubeconfig, kubeContext)
	if err != nil {
		kind := "pod listing"
		if errors.Is(err, errCICacheTrimNotRunning) {
			kind = "pod not running"
		}
		d.ciCacheTrimLogf(kind+tag, "disk_maintenance: ci cache trim"+tag+": %v; nothing trimmed", err)
		d.ciCacheFailDue(ctx, runner, due, s.now(), every, err.Error())
		return false
	}

	at := ciCacheExecTarget{runner: runner, kubeconfig: kubeconfig, kubeContext: kubeContext, pod: pod}
	verdict := true
	for _, v := range due {
		// The lru volume's cap is the setting, in the same KiB the volume is
		// sized in, carried on a copy so the table's cap stays zero.
		if v.lru {
			v.capKiB = gocacheCap / 1024
		}
		// A run that could not reach a verdict is a failed run: the volume's next
		// attempt is the full interval, and the failure raises one item under the
		// volume's key, carrying why that volume's own trim failed (gt-76cz9d, gt-u8n4tx).
		ok, why := d.ciCacheTrimVolume(ctx, mode, at, v, maxAge)
		if ok {
			d.diskMaintConclude(ctx, runner.volumeSchedule(v), "CI cache trim"+tag+" of "+v.name, true, s.now(), every, "")
			// An apply of ci-gocache collects the cache program's counts after its trim
			// (gt-y6e6ux). The collect returns nothing, so it changes no verdict.
			if v.name == ciCacheGocacheVolume && mode == agentconfig.DiskMaintenanceModeApply {
				d.ciGocacheprogStats(ctx, at)
			}
			continue
		}
		verdict = false
		d.ciCacheFailDue(ctx, runner, []ciCacheVolume{v}, s.now(), every, why)
	}
	return verdict
}

// ciCacheTrimScriptArgs is the program a volume's exec runs: sh's -c, the script
// and its arguments, which begin with the volume root and the age in minutes and
// end with extra.
func ciCacheTrimScriptArgs(script string, v ciCacheVolume, minutes int64, extra ...string) []string {
	args := []string{"-c", script, "ci-cache-trim", v.root, strconv.FormatInt(minutes, 10)}
	return append(args, extra...)
}

// ciCacheTrimProgram is the program a volume's exec runs, as the arguments after
// kubectl's "--": a dry run lists for every volume. An lru volume runs the LRU
// program in both modes, at the cap and the floor: list mode for a dry run, so
// the list is the files the apply would remove, and apply mode for the removal.
// A module volume runs its module programs, which take the cap in both modes,
// since the module dry run lists only what the apply would remove. An apply on
// the npm volume runs the npm program, whose removal also empties the npm index;
// an apply on any other capped file volume passes the cap, and an apply on an
// uncapped volume runs the age rule alone, exactly as the trim always has. The
// LRU program's arguments
// are refused when they cannot be built from digits, never passed on.
func ciCacheTrimProgram(mode string, v ciCacheVolume, minutes int64) ([]string, error) {
	capArg := strconv.FormatInt(v.capKiB, 10)
	switch {
	case v.lru && mode == agentconfig.DiskMaintenanceModeApply:
		return ciCacheLRUArgv(agentconfig.DiskMaintenanceModeApply, v.root, minutes, v.capKiB, ciCacheLRUFloorMinutes)
	case v.lru:
		// The program's dry run is its list mode, not the daemon's mode name.
		return ciCacheLRUArgv("list", v.root, minutes, v.capKiB, ciCacheLRUFloorMinutes)
	case v.modules && mode != agentconfig.DiskMaintenanceModeApply:
		return ciCacheTrimScriptArgs(ciCacheModuleListScript, v, minutes, capArg), nil
	case v.modules:
		return ciCacheTrimScriptArgs(ciCacheModuleTrimScript, v, minutes, capArg), nil
	case mode != agentconfig.DiskMaintenanceModeApply:
		return ciCacheTrimScriptArgs(ciCacheListScript, v, minutes), nil
	case v.npm:
		return ciCacheTrimScriptArgs(ciCacheNpmTrimScript, v, minutes, capArg), nil
	case v.capKiB > 0:
		return ciCacheTrimScriptArgs(ciCacheCappedTrimScript, v, minutes, capArg), nil
	default:
		return ciCacheTrimScriptArgs(ciCacheTrimScript, v, minutes), nil
	}
}

// ciCacheTrimVolume runs the trim over one volume and reports whether it reached a
// verdict; when it did not, reason is the first line of the failure or refusal the
// trim logs for that volume, which the volume's item carries (gt-u8n4tx). A volume
// whose program, exec or reply failed is a failed run that names the volume, records
// no stats and removes nothing.
func (d *Daemon) ciCacheTrimVolume(ctx context.Context, mode string, at ciCacheExecTarget, v ciCacheVolume, maxAge time.Duration) (verdict bool, reason string) {
	minutes := int64(maxAge / time.Minute)
	started := d.diskMaintenanceSeams().now()
	tag := at.runner.trimTag()
	// A failure is a run that measured nothing: an apply records it as failed with
	// no stats, and a dry run records nothing at all, since it removes nothing.
	failed := func(ended time.Time) {
		if mode == agentconfig.DiskMaintenanceModeApply {
			d.recordCICacheTrimFailedRun(at.runner, v, started, ended)
		}
	}
	program, err := ciCacheTrimProgram(mode, v, minutes)
	if err != nil {
		d.ciCacheTrimLogf("program refused "+v.name+tag, "disk_maintenance: ci cache trim"+tag+": %s: the volume's program could not be built: %v; nothing trimmed", v.name, err)
		failed(d.diskMaintenanceSeams().now())
		return false, fmt.Sprintf("the volume's program could not be built: %v", err)
	}
	args := append([]string{"exec", "-n", at.runner.namespace, at.pod, "-c", at.runner.container, "--", "sh"}, program...)
	stdout, stderr, err := d.ciCacheTrimKubectlRun(ctx, at.kubeconfig, at.kubeContext, args...)
	ended := d.diskMaintenanceSeams().now()
	if err != nil {
		failed(ended)
		var status interface{ ExitCode() int }
		if errors.As(err, &status) && status.ExitCode() == ciCacheMissingPathExit {
			d.ciCacheTrimLogf("volume path missing "+v.name+tag, "disk_maintenance: ci cache trim"+tag+": %s: the volume path %s is not in the %s container; nothing trimmed", v.name, v.root, at.runner.container)
			return false, fmt.Sprintf("the volume path %s is not in the %s container", v.root, at.runner.container)
		}
		d.ciCacheTrimLogf("exec failed "+v.name+tag, "disk_maintenance: ci cache trim"+tag+": %s: the exec into the %s container failed: %v: %s; nothing trimmed",
			v.name, at.runner.container, err, lastLine(string(stderr)))
		reason = fmt.Sprintf("the exec into the %s container failed: %v", at.runner.container, err)
		if out := lastLine(string(stderr)); out != "" {
			reason += ": " + out
		}
		return false, reason
	}
	// A dry run of an lru volume reads the LRU list program's reply: one line per
	// selected file before the figures, each checked and counted against the
	// volume root. An apply, and every other volume, reads the figures alone.
	// A refusal names its rule and line, never a path.
	var reply ciCacheTrimReply
	if v.lru && mode != agentconfig.DiskMaintenanceModeApply {
		reply, err = parseCICacheTrimSelection(stdout, v.root)
	} else {
		reply, err = parseCICacheTrimReply(stdout)
	}
	if err != nil {
		d.ciCacheTrimLogf("reply unreadable "+v.name+tag, "disk_maintenance: ci cache trim"+tag+": %s: the volume's reply could not be read: %v; nothing trimmed", v.name, err)
		failed(d.diskMaintenanceSeams().now())
		return false, fmt.Sprintf("the volume's reply could not be read: %v", err)
	}

	before := polecatimage.Human(reply.beforeKiB * 1024)
	after := polecatimage.Human(reply.afterKiB * 1024)
	ageText := ciCacheAgeText(time.Duration(minutes) * time.Minute)
	switch {
	case mode == agentconfig.DiskMaintenanceModeApply && v.lru:
		// The selection removes past the age and then, while the volume is over
		// its cap, down to the floor, so the line names the cap, not the age.
		d.logger.Printf("disk_maintenance: ci cache trim"+tag+": %s: removed %d %s, %s to %s, against its cap of %s",
			v.name, reply.removed, v.unit(), before, after, polecatimage.Human(v.capKiB*1024))
	case mode == agentconfig.DiskMaintenanceModeApply:
		d.logger.Printf("disk_maintenance: ci cache trim"+tag+": %s: removed %d %s, %s to %s (older than %s)",
			v.name, reply.removed, v.unit(), before, after, ageText)
	case v.lru:
		// The list selects past the age and then, while the volume is over its
		// cap, down to the floor, so the line names the cap, not the age alone.
		// The list mode reports after equal to before: it knows only the size it
		// starts from, so the line prints that one figure rather than claim the
		// removal changes the volume's size.
		d.logger.Printf("disk_maintenance: ci cache trim dry_run"+tag+": %s: would remove %d %s of %s, against its cap of %s; nothing removed",
			v.name, reply.removed, v.unit(), before, polecatimage.Human(v.capKiB*1024))
	case v.capped():
		d.logger.Printf("disk_maintenance: ci cache trim dry_run"+tag+": %s: would remove %d %s, of %s (older than %s) while it is over its cap of %s; nothing removed",
			v.name, reply.removed, v.unit(), before, ageText, polecatimage.Human(v.capKiB*1024))
	default:
		d.logger.Printf("disk_maintenance: ci cache trim dry_run"+tag+": %s: would remove %d %s, of %s (older than %s); nothing removed",
			v.name, reply.removed, v.unit(), before, ageText)
	}
	if mode == agentconfig.DiskMaintenanceModeApply {
		d.recordCICacheTrimRun(at.runner, v, started, ended, reply)
	}
	d.ciCacheTrimMeasure(mode, at.runner, v, reply)
	return true, ""
}

// recordCICacheTrimRun appends one apply run of v to r's job ledger name, its
// figures in bytes and removed_bytes never below 0. A ledger error is logged and
// changes no verdict, as recordCIEnginePruneRun does.
func (d *Daemon) recordCICacheTrimRun(r ciCacheRunner, v ciCacheVolume, started, ended time.Time, reply ciCacheTrimReply) {
	stats := map[string]int64{
		"claim_bytes_before": reply.beforeKiB * 1024,
		"claim_bytes_after":  reply.afterKiB * 1024,
		"removed_files":      reply.removed,
		"removed_bytes":      max(reply.beforeKiB-reply.afterKiB, 0) * 1024,
	}
	if reply.youngReported {
		stats["young_bytes"] = reply.youngKiB * 1024
	}
	if v.capKiB > 0 {
		stats["cap_bytes"] = v.capKiB * 1024
	}
	run := jobledger.Run{Job: r.trimName() + ":" + v.name, StartedAt: started, EndedAt: ended, Outcome: ciCacheTrimOutcomeOK, Stats: stats}
	d.appendCICacheTrimRun(r, v, run)
}

// recordCICacheTrimFailedRun appends one failed apply run of v to r's job ledger
// name with no stats: a program, exec or reply that failed measured nothing.
func (d *Daemon) recordCICacheTrimFailedRun(r ciCacheRunner, v ciCacheVolume, started, ended time.Time) {
	run := jobledger.Run{Job: r.trimName() + ":" + v.name, StartedAt: started, EndedAt: ended, Outcome: ciCacheTrimOutcomeFailed}
	d.appendCICacheTrimRun(r, v, run)
}

// appendCICacheTrimRun writes one run to the town's job ledger. A ledger that
// cannot be opened or appended is logged once through ciCacheTrimLogf and changes
// nothing else: the ledger records what the trim did, it is not part of doing it.
func (d *Daemon) appendCICacheTrimRun(r ciCacheRunner, v ciCacheVolume, run jobledger.Run) {
	tag := r.trimTag()
	ledger, err := d.diskMaintenanceSeams().jobLedger()
	if err != nil {
		d.ciCacheTrimLogf("job ledger "+v.name+tag, "disk_maintenance: ci cache trim"+tag+": %s: the job ledger could not be opened (%v); the run is not recorded", v.name, err)
		return
	}
	if err := ledger.Append(run); err != nil {
		d.ciCacheTrimLogf("job ledger "+v.name+tag, "disk_maintenance: ci cache trim"+tag+": %s: the run could not be recorded (%v)", v.name, err)
	}
}

// ciCacheTrimMeasure raises or clears r's no-op item for the volume, from a
// trim's reading. The threshold is the volume's cap: the table's constant for a
// capped volume, and the setting the pass copies into the row for ci-gocache. A volume
// with neither a cap nor an lru program has no threshold, so it raises nothing.
// A reading at or under the threshold clears the item. Over it, the lru volume
// raises the item whatever the trim removed, once its run of over-cap readings
// has lasted the floor: its program never selects a file younger than the floor,
// so a volume written faster than its cap ends every trim over the cap with files
// removed, and that reading is the one that says so. A volume merely busy for one
// trim's span does not raise it (gt-mxl8ie). Every other volume raises the item
// only when the trim removed no file; a reading over the threshold after removals
// leaves the item as it is. A dry run measures nothing, since it removes nothing
// by design.
func (d *Daemon) ciCacheTrimMeasure(mode string, r ciCacheRunner, v ciCacheVolume, reply ciCacheTrimReply) {
	if mode != agentconfig.DiskMaintenanceModeApply {
		return
	}
	if !v.capped() && !v.lru {
		return
	}
	key := r.noOpKeyOf(v)
	threshold := v.capKiB * 1024
	after := reply.afterKiB * 1024
	if after <= threshold {
		d.cacheTrimNoOp.clear(key)
		return
	}
	if !v.lru && reply.removed != 0 {
		return
	}
	// The lru volume's floor is what stops its trim: over the cap, every file
	// older than the floor was already selected, so what is left was written
	// inside the last floor minutes. The summary names the floor rather than the
	// max age, which does not apply to that program.
	var summary string
	if v.lru {
		// A run younger than the floor is a volume busy for a moment; it raises
		// nothing until the run has lasted the floor.
		now := d.diskMaintenanceSeams().now()
		if now.Sub(d.cacheTrimNoOp.overFor(key, now)) < ciCacheLRUFloorMinutes*time.Minute {
			return
		}
		summary = fmt.Sprintf("%s%s holds %s, over its cap of %s: what is left was written inside the last %d minutes, which the trim keeps",
			v.name, r.trimTag(), polecatimage.Human(after), polecatimage.Human(threshold), ciCacheLRUFloorMinutes)
	} else {
		summary = fmt.Sprintf("CI cache trim"+r.trimTag()+" of %s removed no %s while the volume holds %s, over its cap of %s: nothing there is older than the max age, or the trim is not reaching it",
			v.name, v.unit(), polecatimage.Human(after), polecatimage.Human(threshold))
	}
	d.cacheTrimNoOp.raise(attention.Item{
		Key:      key,
		Kind:     attention.KindCacheTrimNoOp,
		Severity: attention.SeverityLow,
		Summary:  summary,
	})
}

// ciCacheTrimLogf logs one refusal or failure line of the CI trim, at most once an
// hour for the same kind of fault. The hold keys on kind, not the expanded line: a
// failure carries the failing command's own output, which differs from one retry
// to the next, so a key on the expanded line would let every retry through. A
// key on the format would merge distinct faults that share a format, so each call
// names its kind.
func (d *Daemon) ciCacheTrimLogf(kind, format string, args ...any) {
	if d.diskMaintSchedule.allowLog("ci-cache-trim "+kind, d.diskMaintenanceSeams().now(), cacheTrimRefusalLogInterval) {
		d.logger.Printf("%s", fmt.Sprintf(format, args...))
	}
}

// ciCacheContainerStatus is one container's status in a pod's reply; only its
// running state counts as up.
type ciCacheContainerStatus struct {
	Name  string `json:"name"`
	State struct {
		Running *struct{} `json:"running"`
	} `json:"state"`
}

// ciCacheTrimPod names a pod of runner whose container is running, the one the exec
// goes into, in either the container statuses or, for a native sidecar, the
// initContainerStatuses. A reply with no item list refuses, because an unreadable
// reply would read as no runner at all.
func (d *Daemon) ciCacheTrimPod(ctx context.Context, runner ciCacheRunner, kubeconfig, kubeContext string) (string, error) {
	out, stderr, err := d.ciCacheTrimKubectlRun(ctx, kubeconfig, kubeContext,
		"get", "pods", "-n", runner.namespace, "-l", runner.podLabel(), "-o", "json")
	if err != nil {
		return "", fmt.Errorf("the runner's pods could not be read: %w: %s", err, lastLine(string(stderr)))
	}
	var list struct {
		Items *[]struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Status struct {
				ContainerStatuses     []ciCacheContainerStatus `json:"containerStatuses"`
				InitContainerStatuses []ciCacheContainerStatus `json:"initContainerStatuses"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return "", fmt.Errorf("the runner's pods could not be decoded: %w", err)
	}
	if list.Items == nil {
		return "", errors.New("the runner's pods could not be decoded: the reply names no item list")
	}
	for _, pod := range *list.Items {
		if pod.Metadata.Name == "" {
			continue
		}
		for _, statusList := range [][]ciCacheContainerStatus{pod.Status.ContainerStatuses, pod.Status.InitContainerStatuses} {
			for _, c := range statusList {
				if c.Name == runner.container && c.State.Running != nil {
					return pod.Metadata.Name, nil
				}
			}
		}
	}
	return "", ciCacheNotRunningError{runner: runner}
}

// ciCacheTrimKubectlRun runs one kubectl command against the control cluster.
// It names both the kubeconfig and the context, and runs with the same minimal
// environment the cache trim's kubectl does.
func (d *Daemon) ciCacheTrimKubectlRun(ctx context.Context, kubeconfig, kubeContext string, args ...string) ([]byte, []byte, error) {
	argv := append(diskmaint.KubectlArgs(kubeconfig, kubeContext), args...)
	cmd := exec.CommandContext(ctx, "kubectl", argv...) //nolint:gosec // G204: a fixed program and fixed verbs; the context is refused when it leads with a dash
	cmd.Env = cacheTrimKubectlEnv(d.diskMaintenanceSeams().environ())
	return d.runCmd(cmd)
}
