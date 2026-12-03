> Status: historical (2026-11). Evidence for a shared-module adoption that has not been started. The tables were taken at gastown `627c878ee` and the module at `9bfd7256`; they are not maintained and the per-file rows were dropped. Merged in: gt-zq17ds, gt-b119av.

# Gastown's internal/testpolicy against the shared module

Slice 7 of the shared test-policy module (devops dv-ebt2 programme) replaces gastown's copy of the scanner and checks with the module `gt.local/testpolicy`. This page keeps what the comparison settled and the order the adoption was planned in. The comparison itself can be redone with `git diff --no-index` between the module's directory and `internal/testpolicy/`; no row below was re-checked after 2026-11-14.

## State now

- Not started. `go.mod` does not require `gt.local/testpolicy`, `internal/testpolicy/` still holds its own copy, and no S7 bead was filed (checked 2026-12-02 on origin/main and with `bd search`).
- The module has since been published and devops adopted it (devops `internal/testpolicy/SOURCE`, "adopt gt.local/testpolicy v0.1.0 from the registry", dv-rfc5g). Whether gastown still intends to adopt it is not recorded; ask before filing S7 beads.

## What the comparison settled (2026-11-14)

- The nine rules gastown has beyond the module's five shared ones can register as module `Rule` values: `ScanContext` carries `Fset`, `Tests`, `Prod`, `Allow` and `Imports`, so a gastown rule recomputes what it needs. No module change is needed for them.
- The first adoption bead breaks the API: `ScanDirWithExemptions` gains `extra ...Rule`, so `ScanDir`, `TestPolicy` and `TestScanDirWithExemptions` change with it; the module's scanner has no parse hook, so gastown's one-parse-per-file cache (`srccache.go`, `TestCheckoutFilesAreParsedOnce`) has no counterpart; `FileImports` and `CheckTestCall` are exported in the module and unexported here.
- Two names need care: `"test-file"` is registered by the module, so a gastown rule may not take it (the scan refuses duplicate names); `"allow-reason"` is the module's own violation, so gastown's `RuleAllowReason` and the emission in `applyAllows` are deleted, not wrapped, or every unreasoned exemption is reported twice.
- What stays in gastown whatever happens: the six lists (`unconverted.txt`, `overbudget.txt`, `realgit.txt`, `gitfree.txt`, `docker.txt`, `sweep-host.txt`), their pins and `policy_test.go`. The module carries mechanisms, never the data.
- Not determined then: how devops's copies of the budget, slow-test, script and `cmd/` files differ from gastown's.

## Planned order (sizes in this rig's points)

| Order | Step | Points |
|---:|---|---:|
| 1 | S7.0 add the module; scanner, allow machinery and Rule seam | 5 |
| 2 | S7.1 the nine extra rules as module Rules | 5 |
| 3 | S7.2 lists, split and tier-wall parsing | 3 |
| 4 | S7.4 changed/triggers and the presubmit selectors (`internal/land`, `errbranch`, `gomodrationale`) | 5 |
| 5 | S7.5 slow and scripts checks, `cmd/tierwall` | 5 |
| 6 | S7.3 CPU, budget and `cmd/budget` | 5 |
| 7 | S7.6 the per-Test ratchet | 3 |
| 8 | S7.7 delete the last duplicate; no `replace` for the module remains | 2 |

S7.4 and S7.5 depend only on S7.2; S7.3 waits for a module version that carries devops's budget and ratchet slices. Each step's exit is that the existing `TestScanDirFixtures`, `TestPolicy` and the gate's stages behave as before.

## What the operator does

Publishing a version tag is the operator's act, not a polecat's. Before a step is dispatched, `go get gt.local/testpolicy@v0.N.0` from a gastown checkout must resolve through the registry; a version that does not resolve leaves the step blocked, not green.
