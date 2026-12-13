# Watchdog performance and correctness Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task.

**Goal** Deliver measurable improvements in performance, production size, regression properties and invariant analysis. The user clarified that 100×, 50% and exhaustive coverage are aspirational.
**Architecture** Exercise the Go core through its handlers and the installed system backend. Preserve discovery freshness and platform support.
**Tech stack** Go benchmarks, fuzz tests, race detector and Windows cross-build.

- [x] Baseline core routing, dashboard and local translation against 8f71944.
- [x] Reproduce header filtering failure in internal/core, fix and rerun properties.
- [x] Check discovery ordering against stable sorting before simplifying models.go.
- [x] Map historical regressions to generated cases and document proofs and witnesses.
- [x] Compare benchmarks, count lines and run go test -race ./..., go vet ./... and Windows build.

## Measurements

Apple M3, Darwin arm64. Run from watchdog-go with an available local system model.

    WUF_BENCH_FM=1 go test ./internal/core -run '^$' -bench . -benchtime=1s -count=3 -benchmem

Copy workload_test.go into the baseline checkout for comparison. Medians below compare 8f71944 with the optimized handlers after the second pass. The 128-file catalog contains empty GGUF files. HTTP timings use in-process handlers and omit browser rendering. Translation includes Watchdog and a warm local fm server, with one fixed prompt and 4–5 measured requests per sample.

| Operation | Baseline | Candidate |
|---|---:|---:|
| Last alias lookup | 1.976 µs | 1.755 µs |
| Dashboard HTML | 664 µs | 354 µs |
| Status JSON | 527 µs | 337 µs |
| Health | 2.388 µs | 1.642 µs |
| English to French | 244 ms | 272 ms |

Dashboard baseline ranged from 378 to 788 µs. Timing noise and small samples limit conclusions. Health allocations dropped from 13,059 to 2,169 bytes per operation. Rejected a priority bucket implementation after status memory rose. Production line count fell from 7,959 to 7,662 across Go excluding tests, Swift, HTML and PowerShell. Neither numeric target was achieved.

## Regression evidence

- 1ab5255 and 4e673ee — FuzzDashboard checks the superseding shared numbering on both platforms and port substitution. A literal __PUBLIC_PORT__.gguf used to become 8080.gguf.
- 4b9fdc9 — FuzzBrowserHeaders covers arbitrary map keys. Header.Del canonicalized lowercase keys and missed them. Ordinary parsed HTTP requests generally already have canonical keys.
- c1afbec — FuzzSystemAvailability varies PCC independently. FuzzCatalog exercises Apple backend precedence with explicit paths. FuzzAppleDiscovery checks environment override precedence and executable permissions on macOS.
- e3adc39 — FuzzManagementOrigin checks ports and fetch metadata, FuzzReplay checks POST content after a simulated stale connection, FuzzFMCache checks invalidation, FuzzRiva checks repeated prefix handling, and FuzzCatalog checks stale selection fallback.
- Existing concurrency tests exercise selected schedules. TestSelectionAfterAliasReassignedDuringLease constructs the state after admission for alias shared pointing to first, followed by a refresh mapping shared to second. Previously selectModel switched despite an active lease. The guard rejects this state. This is a helper-level witness.

## Invariants and limits

For a finite header map H define B(k) by lowercased equality to origin or referer, or prefix sec-fetch-. After processing any subset S, the remaining keys are keys(H) minus the elements of S satisfying B. Initially S is empty. Each iteration removes only the current matching key, preserving the statement. No unvisited key is removed, so termination gives precisely the complement of B. Values of retained keys are unchanged. This assumes exclusive map access.

For Riva string user content x and fixed nonempty target, the transformation T either leaves x beginning with the translation prefix or prepends that prefix. Both cases imply T(T(x)) = T(x). This proof concerns content only. It does not assert that an existing prefix names the desired language.

Catalog uniqueness is false. A directory alpha containing weights.gguf and a sibling alpha.gguf yield the same ID. FindModel selects the first match. At baseline refresh membership was also false. Removing the current file and refreshing an empty catalog retains a nonempty current ID. Duplicate IDs remain ambiguous. See the catalog correction below.

The arguments are manual and scoped. Historical coverage excludes unknown pre-import fixes, platform installation and packaging behavior, and exhaustive concurrent schedules. Windows was cross-compiled only. No project-wide formal verification or 100× inference result follows from these tests.

## Second pass

- [x] Add Windows property coverage for isolated registry keys and ownership. Cross-compile before and after sharing the registry operations.
- [x] Generate Apple environment and settings request cases. Consolidate duplicate HTTP validation.
- [x] Check concurrent lease transitions and alias resolution. Re-run verification and measure production size.

### Evidence and scope

Warm routing includes file presence, alias resolution, admission and release with a fake ready process. Three 600 ms samples on 8f71944 gave a median of 4.291 µs and 17 allocations. The candidate measured 3.062 µs with the same settings and 3.100 µs with one-second samples, both at 12 allocations. The backend benchmark includes real Apple inference and remained slower in this small sample. No response cache was introduced.

Production lines include the new winreg package. Recount from the repository root using

    git ls-files -co --exclude-standard '*.go' '*.swift' '*.html' '*.ps1' ':!*_test.go' | xargs wc -l

FuzzSettingsBoundary exposed a malformed JSON media parameter accepted by both settings handlers. The shared handler now rejects parse errors. FuzzRegistrationStatus exercises partial Chrome and Edge installations and damaged agent files. FuzzLoginAgentOwnership exposed three false matches in the previous XML parser. A duplicate label, an extra integer field and an integer inside ProgramArguments each allowed removal. All three witnesses now leave the temporary file intact. The macOS lifecycle test uses a fake bootout to avoid touching the login session. FuzzRegistryOwnership and TestDefaultAndNamedValues cross-compiled for Windows amd64. Their runtime behavior is unverified here.

### Lease invariant

Let n be active leases and L the limit for current identity (ID, path, backend type). Assume a manager initialized by NewManager, all starts through WithModel and no external mutation of its internal fields. The claim is 0 ≤ n ≤ L and constant identity while n > 0. Initially n = 0. The single gate serializes admissions and explicit switches. Selection rejects a different identity at positive occupancy and rejects n ≥ L. Each accepted increment holds the gate from selection through increment, during which completions can only decrease n. A switch at n = 0 sets an identity whose limit is at least one. Refresh updates current only without a process, active lease or gate holder, and wake rejects empty IDs before a lease is counted. Every counted lease owns exactly one deferred decrement. Stop can cancel a lease but does not decrement its counter or replace the current identity. Thus every transition preserves the bounds and identity claim. This says nothing about fairness, eventual cancellation or process liveness.

TestAdmissionStateSpace checks 504 selection cases (24 backend/occupancy pairs × 3 catalog variants × 7 aliases). The old ID-only comparison could admit a different path sharing the current ID while another response was active. The revised code compares all three identity fields and resolves the alias once per admission attempt. Disk freshness and duplicate alias ambiguity remain separate concerns.

Final local checks passed with go test -race -count=1 ./..., go vet ./..., Windows amd64 test compilation, vet and build, and git diff --check. No native Windows execution or proof covering every subsystem has been performed.

## Third pass

- [x] Profile dashboard status. Test discovery changes, symlinks, nested weights and filesystem freshness before reducing metadata calls.
- [x] Check native messaging framing and historical configuration migration with generated inputs.
- [x] Compare equivalent workloads with the baseline and verify builds, race checks and proof boundaries.

On the same 128-file fixture, flat discovery fell from 299 to 112 µs and GGUF command preparation from 217 to 79 µs. Nested scans still cost about 2.4 ms. A short 500 ms sample measured 167 µs for HTML and 146 µs for status JSON. These are single samples. Production size is 7,666 lines. Ordinary entries now use directory enumeration metadata, so concurrent deletion may be observed on the next scan. Directory and broken symlinks are skipped for nested weights and projectors.

FuzzRefreshChanges checks mutations between scans. FuzzLegacyArguments covers the seven removed flags and preserves the literal suffix after --. FuzzNativeFraming checks exact frame boundaries and rejects invalid UTF-8, invalid JSON, oversized and truncated requests. The read/write limits are asymmetric. A JSON string containing 65,535 ASCII letters occupies 65,537 bytes, so WriteMessage accepts it but ReadMessage rejects it. Race tests, both vet targets and Windows build and test compilation passed.

## Tray client

- [x] Generate response framing and action status cases, reproduce false successes and consolidate the client request paths.

The first JSON decoder accepted a valid prefix followed by a second document or trailing padding beyond the 1 MiB limit. Reading the bounded body to EOF and unmarshalling the entire byte slice rejects both. Success also requires HTTP 200 and an explicit ok status, with stopped accepted for stop. FuzzTrayResponses and TestTrayResponseSizeLimit cover these witnesses. After consolidation production size is 7,651 lines. Race, vet and Windows compilation checks passed.

## Subtitle processing

- [x] Check timestamp boundaries and merge equivalence against a reference, then compare throughput.

BenchmarkMergeSubtitles (1,000 short cues, 300 ms sample) went from 352,632 to 29,708 ns/op and 824,414 to 37,680 B/op. This measures merging alone. FuzzMergeSubtitles compared the old and new algorithms in 8,407 executions. Concatenating with a space makes the field counts additive. The final non-space rune belongs to the last nonempty trimmed segment. Inductively these two values and the accumulated interval give the same split decisions as rescanning the entire group. This does not prove ordered timestamps. For example, two punctuated cues with the same start time leave the first cue with zero duration under the existing clipping rule.

FuzzSubtitleIntervals reproduced negative starts, int64 overflow and nonfinite timestamps. For JSON3, d = max(duration, 200) is positive. Requiring 0 ≤ start ≤ MaxInt64 − d before addition ensures start < end ≤ MaxInt64. Text timestamps are checked before conversion. Both fuzz targets, race tests, vet and Windows compilation passed. Production count is 7,677 lines.

### Timeline correction

FuzzSubtitleTimeline reproduced [200,200) and [500,100) from positive-duration inputs. ParseSubtitles now stably orders cues before roll-up. MergeSubtitles allows simultaneous speakers to overlap and only clips at strictly later starts. Proof by induction on positive input intervals: appending preserves positivity, merging takes a maximum including the previous end, and clipping takes the minimum of two values strictly above the previous start. This proves positive duration, not absence of overlap. The new property passed 58,051 executions, and the existing reference comparison remains scoped to strictly increasing starts.

## Translation latency and payload fidelity

- [x] Measure the same warm Apple model with and without the proxy.
- [x] Check JSON numeric fidelity and trailing data rejection, then verify race and cross-builds.

With WUF_BENCH_FM=1 and -bench '^BenchmarkLocalTranslation$' -benchtime=6x -count=2, direct calls averaged 237.2 and 236.6 ms per batch versus 244.8 and 237.6 ms through Watchdog. The model is warm, sends no stream and must return Bonjour. Sequential batches cannot isolate small proxy costs. The baseline 100× target is about 2.44 ms, far below the observed time for fresh local inference.

FuzzReplay found seed 9007199254740993 became 9007199254740992 through float64. JSON decoding now retains the numeric token and requires EOF after one object under the byte limit. FuzzJSONObject checks int64 values and trailing bytes. Both targets passed short runs. Production size is 7,680 lines. Race, both vet checks and Windows compilation passed.

## Catalog membership

- [x] Reproduce stale sleeping selection and check refresh during active leases, startup and catalog replacement.

When no child, lease or gate holder exists, refresh retains an exact member or selects a member with the same ID, falling back to the first entry. Empty catalogs clear selection. Each case yields a member or an empty model, and the mutex prevents a concurrent gate acquirer from reading a partial update. Active selections deliberately may outlive catalog membership. Tests cover removal and replacement, and the generated mutation test passed 3,479 executions. Race tests, vet and Windows compilation passed.

## Dashboard polling

- [x] Measure conditional status transfers and check that both catalog and state mutations invalidate prior responses.

Sleeping dashboard polls reuse the last full response's SHA-256 ETag. Manual refresh and running countdowns still request full snapshots. On the 128-model fixture an unchanged response saved 26,096 body bytes per poll and used 79,722 B/op versus 110,076 B/op. Server processing remained about 157 µs versus 154 µs for a full response. No CPU speedup is claimed. Revalidation assumes collision resistance. The server still rescans before comparing tags. FuzzStatusRevalidation passed 5,256 executions before route consolidation, followed by the race suite, vet, Windows compile checks and a Node simulation of the actual fetchStatus function.

## Icon generation

- [x] Benchmark the CLI's generator and compare every output byte before and after sharing repeated rendering.

GenerateIcons reuses ready and sleeping image encodings and copies their non-overlapping preview columns. All 18 files compared byte-for-byte equal to the pre-change CLI output. The benchmark dropped from 733 to 452 ms, with 16,459 versus 2,064 allocations per run. These are short samples of asset generation, separate from runtime inference.

## Windows menu consistency

- [x] Share model action rules between both Windows menus and test offline and active transitions.

The tray popup and panel now use the same state labels and model enablement predicate. A disconnected popup previously retained its last model flags. Updates now clear the checks and disable those choices. FuzzModelMenuState passed 68,828 portable executions. The native handle regression test compiled for Windows amd64 but was not executed. Production size is 7,677 lines (282 fewer than baseline). Race, vet and Windows build checks passed.

## Historical packaging fixes

- [x] Exercise both Go license layouts and compare generated icons to tracked shipping assets.

The 17 commits reachable from all local refs and a GitHub search for closed issues and PRs (zero results) yielded no additional issue tracker examples. For 7bba75b, FuzzGoLicenseLayout exercises all eight presence combinations of root, parent and destination licenses and arbitrary file contents. The destination must never be overwritten. An actual temporary macOS build passed strict deep codesign verification, LSUIElement was true, and its license and dashboard matched source bytes. TestIconStateEquivalence now compares all 11 shipped SVG, ICO and ICNS files against regenerated assets, normalizing SVG checkout line endings. The test covers the source drift reported in UI-REVIEW-20261024. These checks do not cover an external Apple server's body-size limit or removed pre-import Laya code.

## Queued admission

- [x] Enumerate reachable lease counts across backend changes and reproduce cancellation concurrent with gate availability.

TestCancelledGateCannotChangeSelection forces cancellation while select evaluates the waiting channels. The old code sometimes picked the free gate and changed a to b. The new check releases the gate before selection when cancellation is already visible. Cancellation after this check remains possible. TestAdmissionTransitionClosure traverses the seven occupancy states of one Apple and one GGUF backend. It checks six admission operations per state, plus five modeled release edges. Induction on path length gives closure for this abstraction because its initial state and all successors are checked. Counter increments and releases are modeled, while selection and gate ownership use production code. Both checks passed 100 race-enabled repetitions.

### CI compatibility and local replies

- [x] Repeat tests on the workflow's Go 1.24 toolchain. Go 1.24.13 compressed PNGs differently from 1.27.1. Compare decoded images, directory offsets, dimensions and container sizes across toolchains. Same-toolchain byte comparison still applies to alias files.
- [x] Test health reply boundaries and use the same bounded decoder for local control and tray responses.

The old health probe accepted a valid response followed by another object and a 65,608-byte reply. FuzzHealthReply passed 7,656 executions after switching to the shared full-body check. Stop and tray requests share that check. Subtitle diagnostics now also reject bodies above their limit instead of silently truncating them. Go 1.27 race and vet, Go 1.24.13 tests and vet, and Windows amd64 Go 1.24.13 build, test compilation and vet passed.

## macOS process verification

Both the standalone core and the Go 1.24.13 app's packaged core passed a loopback HTTP run with temporary data, independent ports and /usr/bin/fm. Each run checked the process ID, rendered dashboard URL, initial sleeping state, explicit wake, French translation of Hello, sleep, automatic re-wake, a second translation, request and active counts, shutdown exit code and backend port release. These checks passed before and after moving manager construction immediately before API creation. API.Close now owns manager shutdown without a second deferred Manager.Stop. The packaged app passed deep strict signature verification. The menu bar, browser registration and installed user settings were not exercised by this run.

The previous full macOS fuzz sweep covered 24 runnable targets with 654,091 executions and no recorded failure. FuzzRegistryOwnership requires a native Windows host.

## Duplicate IDs

- [x] Test selection by explicit path, restart, reverse switch and removal with two files sharing an ID.

An explicit switch from same/model.gguf to same.gguf previously persisted only the shared ID. Restart selected the nested file. The optional path now breaks ties only for an exact ID and path in the discovered list. An absent path falls back to the legacy alias lookup, then the first available model. The loader keeps whitespace for path-bearing IDs while retaining legacy ID trimming. TestDuplicateModelRestart checks both orders and removal. FuzzSavedSelection passed 1,110 executions. Bare ID ambiguity remains when callers supply no path. Go 1.27 race and vet, Go 1.24.13 tests, Windows build, test compilation and vet passed.

## Duplicate selections in user interfaces

- [x] Require snapshot selection to distinguish entries sharing a model ID and exercise all three clients.

For duplicate IDs and local IDs shadowed by reserved aliases, the API adds switch_key on matching models and current_model_path on the selected entry. The original id field and unambiguous-ID response contract remain unchanged. Refresh updates the selection marker while a lease is active. The dashboard function ran in a Node DOM simulation with spaces, an ampersand and Unicode in paths. The selected button and decoded request path matched for both entries. Swift type checking, Windows compilation, vet, Go 1.24 tests and Go 1.27 race tests passed. Native UI clicks were not tested. Clients that send only the original ID still receive the first match.

- [x] Exercise menu key round trips for default and Apple aliases, then disambiguate shadowed local IDs and rerun tests.

TestCatalogSwitchKeyRoundTrip failed for default, Apple Foundation Models and the active system or permissive alias before the fix. Both Apple configurations now pass. Go race tests, Go 1.24 tests, vet and Windows amd64 cross-build checks passed. Production count is 7,738 lines, down 221.
