package templates

import "slices"

// The image versions the daemon container and its compose file run at, in one
// table, so a Dockerfile and a template that both name an image read the same
// string instead of each carrying its own copy.
//
// Every reference names a version: a moving tag such as `latest` would make a
// container restart run a different image than the one the deployer built and
// the ladder proved. The daemon's own image is the exception and is not here:
// it is a local tag the deployer builds from this host's binaries
// (`gt-daemon:<rev>`), never something pulled by name.
const (
	// DoltVersion is the Dolt client and CI version the daemon and polecat images
	// install, and the version the scratch project's Dolt server runs. It is not
	// the version of the town's own Dolt server, which is TownDoltServerVersion.
	DoltVersion = "2.3.2"

	// TownDoltServerVersion is the town's own Dolt server container's version. That
	// container is made by hand, so a server move must change this line.
	TownDoltServerVersion = "2.7.5"

	// TownDoltServerPriorVersion is the town server's Dolt version an image not yet
	// rebuilt still carries; the squash lab accepts it until the images rebuild,
	// and a later bead removes it.
	TownDoltServerPriorVersion = "2.7.2"

	// DoltImageDigest pins the official Dolt image the daemon image copies its
	// client from: the OCI index digest of dolthub/dolt:2.3.2 (linux/amd64 and
	// linux/arm64), read with `crane digest dolthub/dolt:2.3.2` on 2026-10-29. A
	// tag can move; the digest cannot, so the client the image carries is the one
	// that was read. Moving DoltVersion means reading the new tag's digest.
	DoltImageDigest = "sha256:9a077bc9c8cb6604a6d458c734096b482735f640144e5665b36161d560f14861"

	// DaemonBaseImage is the base image the daemon image builds on, the same
	// one deploy/polecat/Dockerfile uses.
	DaemonBaseImage = "ubuntu:24.04"

	// ClaudeCLIVersion is the claude CLI the daemon image carries: the exact
	// version om's reviewer backend runs (claude -p --model haiku). It is the
	// version the operator's host runs, so the image and the host agree.
	ClaudeCLIVersion = "2.1.314"

	// ClaudeCLISHA256 is the sha256 of the linux-arm64 claude binary at
	// ClaudeCLIVersion, taken from Anthropic's release manifest at
	// https://downloads.claude.ai/claude-code-releases/2.1.314/manifest.json
	// (fetched 2026-10-30, platform linux-arm64, the glibc build the ubuntu:24.04
	// base needs). It is 64 lower-case hex digits; a fetch whose bytes differ is
	// refused.
	ClaudeCLISHA256 = "a66c0a8f5d0c87a439953d797985192bbcbaefbce2e0d7b2eaa8df30ef0f3ef2"

	// ClaudeCLIURLFormat is the artifact URL the linux-arm64 claude binary is
	// fetched from, with the version filled in. It is the town's copy of the
	// publisher's file, in the bot-registry Forgejo generic package claude-cli,
	// so a DNS or network failure outside the town cannot fail the build. A
	// version bump uploads the new binary to that package first; the publisher
	// URL it comes from is ClaudeCLIUpstreamURLFormat. Keep it beside
	// ClaudeCLIVersion so a version bump reads the URL it changes.
	ClaudeCLIURLFormat = "http://forgejo:3000/api/packages/bot-registry/generic/claude-cli/%s/claude"

	// ClaudeCLIUpstreamURLFormat is the publisher's URL for the same binary,
	// with the version filled in: the manifest's download path for the platform.
	ClaudeCLIUpstreamURLFormat = "https://downloads.claude.ai/claude-code-releases/%s/linux-arm64/claude"

	// sweepDockerImageDigest is the digest of docker-mirror's image index in the
	// town registry: the upstream dind image of that name, copied
	// there so an upstream deletion cannot stop image builds (gt-ah4ui7). The
	// mirror holds linux/amd64 and linux/arm64 only — upstream had already lost
	// its other platforms' blobs — so the copy's digest differs from the
	// upstream one (gt-mkz6uw). A re-pin pushes the platforms to docker-mirror
	// before the digest changes, and takes the digest that push prints:
	//
	//	crane index filter --insecure <upstream>@<digest> --platform linux/amd64 --platform linux/arm64 -t forgejo:3000/bot-registry/docker-mirror:<first 8 of the upstream digest>
	sweepDockerImageDigest = "sha256:4841370c4591cb771614a7766d4a539ea0d36ea437a960f652e947c1b13962fc"

	// SweepDockerUpstreamImage is the Docker Hub image index the town mirror
	// (sweepDockerImageDigest) was copied from, read 2026-12-23, and the
	// recovery path when the town registry, and with it docker-mirror, is lost:
	// build with POLE_DOCKER_CLI_IMAGE set to this reference. Its linux/amd64
	// and linux/arm64 entries are the mirror's two images. A re-pin of the
	// mirror re-pins this too. It stays out of DigestPinnedImages: docker.io
	// redirects to registry-1.docker.io and the pin check refuses a redirect to
	// another host.
	SweepDockerUpstreamImage = "docker.io/library/docker@sha256:4bbc7223f81db790097c6dea42fb93e05b8fead4f0431fbe6ccaba6e8473201c"

	// SweepDockerUpstreamWarningMarker starts every warning the images preflight
	// prints about SweepDockerUpstreamImage, so a build log's line is found by
	// this text alone.
	SweepDockerUpstreamWarningMarker = "warning: the upstream source"

	// SweepDockerUpstreamNotServed is the dead-layers warning's text, which
	// follows the marker and image in the warning line.
	SweepDockerUpstreamNotServed = "has layers the registry no longer serves"

	// DindImage is the Docker engine the daemon's own compose service runs in
	// every render, pinned by digest rather than tag so a restart runs the
	// engine the ladder proved. It is the town's mirror of the dind tag's image
	// (sweepDockerImageDigest), the same reference SweepDindImage names, so an
	// upstream deletion cannot stop the daemon from starting (gt-1mhhh8).
	DindImage = "forgejo:3000/bot-registry/docker-mirror@" + sweepDockerImageDigest

	// ScratchForgeDindImage is the Docker engine the scratch forge's own dind
	// service runs: Docker Hub's 28.5-dind image index, pinned by digest and
	// named at Docker Hub's API host, because docker.io redirects and the pin
	// check refuses a change of host. It cannot be the town's mirror, because
	// the scratch Forgejo stack must not name the live forge host (gt-1mhhh8).
	// It named data.forgejo.org until that registry deleted the digest and
	// every image build's preflight failed (gt-52wb33).
	ScratchForgeDindImage = "registry-1.docker.io/library/docker:28.5-dind@sha256:2a232a42256f70d78e3cc5d2b5d6b3276710a0de0596c145f627ecfae90282ac"

	// SweepDindImage is the Docker engine the sweep runner's sidecar runs, and the
	// image the polecat image's docker client is copied from (gt-2u79h). It is
	// the town's mirror of the dind image, so the client and the engine are one
	// build and an upstream deletion cannot stop image builds (gt-ah4ui7).
	// deploy/polecat/Dockerfile's DOCKER_CLI_DIGEST ARG moves with it:
	// TestPolecatImageInstallsDockerCLIPinned holds that ARG equal to
	// SweepDindImage.
	SweepDindImage = "forgejo:3000/bot-registry/docker-mirror@" + sweepDockerImageDigest

	// DoltServerImage is the Dolt SQL server the scratch project runs, at the
	// version DoltVersion names, so the scratch town's Dolt and the daemon
	// image's client are one version. It is pinned by the digest of the image
	// index of that tag, read from Docker Hub's registry API on 2026-10-30
	// (docker-content-digest of dolthub/dolt-sql-server:2.3.2). DoltImageDigest
	// does not carry over: a digest names one repository, and that one is
	// dolthub/dolt. Moving DoltVersion means reading this tag's digest too. The
	// tag stays in the reference for the reader; the digest is what docker pulls.
	DoltServerImage = "dolthub/dolt-sql-server:" + DoltVersion + "@sha256:38d5e900583267f35e36ad738e13f202e62860b351aa4c088dceaf7dbaed7ab6"

	// ForgejoImage, ForgePostgresImage and ForgejoRunnerImage are the throwaway
	// Forgejo stack the scratch project runs for the L2 window, at the versions
	// the operator's live Forgejo compose project (~/forgejo/compose.yml) runs,
	// so the ladder proves the daemon against the forge it will meet.
	// ForgejoImage is the image the live server has run since 2026-12-26, and
	// its digest is the one read from that server; the server manifest names
	// the same reference. The other two are tags, as the live project names
	// them. The scratch project's engine for the runner is DindImage.
	ForgejoImage       = "data.forgejo.org/forgejo/forgejo:17.0.5@sha256:cc87192575a363d76959d00d45a59d6412e965b48f06d43dca326fbbfaa0a8c5"
	ForgePostgresImage = "postgres:17.11"
	ForgejoRunnerImage = "data.forgejo.org/forgejo/runner:13.2.0"
)

// DigestPinnedImages returns every image reference the package pins by digest,
// each distinct reference once and sorted, for a verifier that checks one list
// rather than naming the constants itself.
func DigestPinnedImages() []string {
	images := []string{DoltServerImage, DindImage, SweepDindImage, ScratchForgeDindImage, ForgejoImage}
	slices.Sort(images)
	return slices.Compact(images)
}

// ClientToolPin is one pinned client program of the daemon image (see
// DaemonClientTools).
type ClientToolPin struct {
	Name   string
	URL    string
	SHA256 string
	Member string
	// UpstreamURL is the publisher's URL, fetched when Builder.UpstreamDownloads is set.
	UpstreamURL string
}

// DaemonClientTools are the client programs the daemon image carries beside gt,
// bd, om and claude, each a pinned linux-arm64 download whose sha256 the
// deployer verifies before it writes the file the Dockerfile COPYs. Name is
// that file's name in the build context and in /usr/local/bin. A Member names
// the file to take out of a .tar.gz download; empty means the download is the
// binary itself. The sha256 is of the download as published.
//
// Each download is the town's copy of the publisher's file, in a bot-registry
// Forgejo generic package, so a DNS or network failure outside the town cannot
// fail the build. A re-pin uploads the new file to that package first; the
// publisher URL it comes from is the pin's UpstreamURL, named in the list below.
//
//   - openshell is NVIDIA/OpenShell's v0.1.12 release asset (the version the
//     gt-sbx gateway runs), from https://github.com/NVIDIA/OpenShell/releases/download/v0.1.12/
//     openshell-aarch64-unknown-linux-musl.tar.gz; sha256 from that release's
//     openshell-checksums-sha256.txt (read 2026-12-14).
//   - docker is the static client from
//     https://download.docker.com/linux/static/stable/aarch64/docker-29.8.2.tgz,
//     the version inside the sweep engine (SweepDindImage). Docker publishes no
//     checksum file, so this sha256 is our own pin of the download: it was
//     taken from the download of 2026-11-01 (trust on first use), so it guards
//     later builds against change, not the first download. ACCEPTED-RISK:
//     gt-sx34i, with the digests recorded on that bead.
//   - kubectl is the cluster node's v1.37.0 binary from
//     https://dl.k8s.io/release/v1.37.0/bin/linux/arm64/kubectl, sha256 in kubectl.sha256.
var DaemonClientTools = []ClientToolPin{
	{
		Name:   "openshell",
		URL:    "http://forgejo:3000/api/packages/bot-registry/generic/openshell/v0.1.12/openshell-aarch64-unknown-linux-musl.tar.gz",
		SHA256: "8eb74835466f39ca82d053462441680704b858410eacc42a9d5d9b735ea9f6bd",
		Member: "openshell",

		UpstreamURL: "https://github.com/NVIDIA/OpenShell/releases/download/v0.1.12/openshell-aarch64-unknown-linux-musl.tar.gz",
	},
	// Docker publishes no checksum file beside this tgz, so the docker sha256 is
	// our own hash of the download, not a publisher digest (trust on first use;
	// accepted risk, gt-sx34i).
	{
		Name:   "docker",
		URL:    "http://forgejo:3000/api/packages/bot-registry/generic/docker/29.8.2/docker-29.8.2.tgz",
		SHA256: "76a624e4a8e5da654d1150e808175125efb5a6f1b6aa1cbd9caee18f51047a50", // docker-29.8.2.tgz, hashed after a direct download (2026-11-02)
		Member: "docker/docker",

		UpstreamURL: "https://download.docker.com/linux/static/stable/aarch64/docker-29.8.2.tgz",
	},
	{
		Name:   "kubectl",
		URL:    "http://forgejo:3000/api/packages/bot-registry/generic/kubectl/v1.37.0/kubectl",
		SHA256: "922df28df248cc00a9e025f947704f1d1482de64ece54cfe57e61f19eaf1eef3", // equals dl.k8s.io/release/v1.37.0/bin/linux/arm64/kubectl.sha256 (2026-11-02)

		UpstreamURL: "https://dl.k8s.io/release/v1.37.0/bin/linux/arm64/kubectl",
	},
}
