# FlickMate Go | Verification record

> **Integrated locally on 30 December 2026.** All nine changes below are now in the actual FlickMate Go working tree. The 29 reviewed paths matched the tested proposal. The accompanying patch is a historical comparison. Do not apply it again.
>
> The integrated project passed module verification, Go vet, 15 tests and the race detector with 70.0% statement coverage. Live Gemini testing was skipped. The Linux amd64 build succeeded with CGO disabled. No commit, push or Render deployment was made. The original review below describes the pre-integration state.

30 December 2026 · Windows amd64 · Go 1.26.10 · Working tree at `9a8b454`

## Executed checks

| Check | Baseline | Isolated proposal |
|---|---|---|
| go mod verify | pass | pass |
| go vet ./... | pass | pass |
| Top-level tests | 10 passed, 1 skipped | 15 passed, 1 skipped |
| go test -race -count=1 ./... | pass | pass |
| Coverage | 66.2% | 70.0% |

The default compiler did not support 64-bit cgo. The successful race runs used the project’s 64-bit GCC toolchain. A fresh MongoDB 7.0.24 loopback replica was used for each integration run and shut down afterwards. The code copies had no real environment file. The live Gemini opt-in was off. Provider responses were fixtures. There was no outbound test mail, push or payment.

Module verification checks downloaded module contents against local cache records. No advisory scan was run. The [Go race detector](https://go.dev/doc/articles/race_detector) covers executed code paths only. Top-level counts exclude individual assertions.

## Statement coverage

| Package | Baseline | Isolated proposal |
|---|---|---|
| cmd/api | 0 / 63 (0.0%) | 8 / 78 (10.3%) |
| internal/controllers | 1555 / 2264 (68.7%) | 1643 / 2281 (72.0%) |
| internal/middleware | 33 / 42 (78.6%) | 37 / 43 (86.0%) |
| internal/repository | 31 / 39 (79.5%) | 31 / 39 (79.5%) |
| internal/routes | 60 / 61 (98.4%) | 60 / 62 (96.8%) |
| internal/services | 363 / 614 (59.1%) | 408 / 621 (65.7%) |
| total | 2042 / 3083 (66.2%) | 2187 / 3124 (70.0%) |

Coverage profiles used atomic counters and included all packages under the module. Figures combine statement blocks across test packages. The number of statements changed. Routes gained a recovery log statement that the fixture suite does not exercise. Route package coverage does not measure endpoint coverage.

## Test inventory

| Test | Baseline | Isolated proposal |
|---|---|---|
| `TestCatalog` | pass | pass |
| `TestCatalogRedirectPolicy` | added | pass |
| `TestConcurrentAnime` | pass | pass |
| `TestGeminiOptIn` | skip | skip |
| `TestGeminiPicks` | pass | pass |
| `TestGoogleExpoReturns` | pass | pass |
| `TestGoogleRedirect` | pass | pass |
| `TestHTTP` | pass | pass |
| `TestIntegrations` | pass | pass |
| `TestListenAddress` | added | pass |
| `TestMobile` | pass | pass |
| `TestNativeDelivery` | pass | pass |
| `TestPreviewOrigins` | added | pass |
| `TestQuizGeneration` | pass | pass |
| `TestRegionalCalendar` | added | pass |
| `TestServiceLogFields` | added | pass |

Existing test functions were extended for contact status transitions, a worker cancelled during provider acknowledgement, stopped worker lifecycle, repeated Stripe confirmation through the browser return, a password change and session replacement, a two-page leaderboard tie, and catalog fallback for recommendations and insight.

## Remaining evidence gaps

The proposed run still has no statement coverage for the main process function, the SMTP send function or Firebase client construction. Mocked HTTP responses cannot establish live token exchange, inbox delivery, device notification display or real payment settlement. Production observability, traffic, installed indexes and effective deployment variables were not measured. No performance improvement percentage is inferred.

## Reproduction

Use the reviewed working tree and a disposable loopback MongoDB replica named flickmate on port 27018. Run the same steps in the original and proposed copies. The tests create and drop their own named test databases. Use a fresh PowerShell session at the repository root.

```powershell
$env:GIN_MODE = 'release'
$env:FLICKMATE_LOCAL_TEST = '1'
$env:FLICKMATE_GEMINI_TEST = '0'
$env:CGO_ENABLED = '1'
$env:PATH = (Resolve-Path '.local/test-toolchain/w64devkit/bin').Path + ';' + $env:PATH
$env:CC = 'gcc'
go mod verify
go vet ./...
go test -count=1 -covermode=atomic -coverpkg=./... -coverprofile=coverage.out ./...
go tool cover -func=coverage.out
go test -race -count=1 ./...
```

The path above names the local compiler used for these Windows tests. An equivalent 64-bit cgo toolchain can be substituted. The isolated runs used a cached dependency set with GOPROXY off and GOWORK off.

## Patch contents

29 files differ between the two copies. The diff includes regression tests and launcher configuration. Only the review artifacts were added to the project documentation.

- `README.md`
- `cmd/api/main.go`
- `cmd/api/main_test.go`
- `internal/controllers/account.go`
- `internal/controllers/auth.go`
- `internal/controllers/collections.go`
- `internal/controllers/delivery.go`
- `internal/controllers/discussions.go`
- `internal/controllers/http.go`
- `internal/controllers/library.go`
- `internal/controllers/moderation.go`
- `internal/controllers/polls.go`
- `internal/controllers/profile.go`
- `internal/controllers/providers_test.go`
- `internal/controllers/reviews.go`
- `internal/controllers/schedule.go`
- `internal/controllers/social.go`
- `internal/controllers/support.go`
- `internal/middleware/http.go`
- `internal/middleware/http_test.go`
- `internal/routes/api_test.go`
- `internal/routes/observability_test.go`
- `internal/routes/quiz_test.go`
- `internal/routes/routes.go`
- `internal/services/catalog.go`
- `internal/services/regional.go`
- `internal/services/regional_test.go`
- `scripts/start-android.ps1`
- `scripts/start-local.ps1`