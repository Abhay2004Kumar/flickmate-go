# FlickMate Go | Defensive engineering review

> **Integrated locally on 30 December 2026.** All nine changes below are now in the actual FlickMate Go working tree. The 29 reviewed paths matched the tested proposal. The accompanying patch is a historical comparison. Do not apply it again.
>
> The integrated project passed module verification, Go vet, 15 tests and the race detector with 70.0% statement coverage. Live Gemini testing was skipped. The Linux amd64 build succeeded with CGO disabled. No commit, push or Render deployment was made. The original review below describes the pre-integration state.

30 December 2026 · Working tree at `9a8b454` · Windows amd64 · Go 1.26.10

**Start with delivery reliability.** An interrupted database acknowledgement can cause a second send. Separately, a customer can see “queued” while the first retry is already scheduled. Both changes preserve the mobile API contract and have regression tests in the proposal.

[Complete source and test diff](./flickmate-go-proposed.patch) · [Test results and coverage](./flickmate-go-verification.md)

The proposal was built and tested in a separate copy. The application source, existing database, mobile and Next.js projects, and Render deployment were left untouched. File references below use the baseline working tree, including the existing uncommitted launcher and Google sign-in changes.

## Scope and decision guide

I inventoried 36 Go files including seven test files. I followed selected request, persistence, provider and worker paths. The main router registers 90 explicit method and path combinations, excluding automatic HEAD handlers and the conditional local Google callback. Its wrapper selects 20 public, 15 database, 47 member and 8 optional registrations. These are registration counts. They do not measure permission coverage.

This review covers defensive controls, data minimization, reliability, performance and regression tests. It does not certify security. No targeted vulnerability discovery, exploitation, production probing, dependency advisory scan or inspection of real secrets was performed. The priorities indicate rollout order. Measured results come from local fixtures and a temporary MongoDB replica.

| Priority | Proposed change | Evidence and rollout consideration |
|---|---|---|
| First | Preserve queue results during worker shutdown | Mock provider responded during cancellation. The test confirmed the receipt was stored. |
| First | Correct first-retry status | Tests distinguish a first send in flight from a retry awaiting execution. |
| Next | Narrow member and badge reads, record sanitized service errors | Session lifecycle and log template checks passed. Review production log retention separately. |
| Stage with configuration | Explicit browser origins and hosting port selection | Local tests passed. Review actual Render values and web preview origins before rollout. |
| Stage with measurements | Stable list ordering, fewer redundant reads, cancellation and bounded concurrency | Equal scores across two pages and regional results tested. Compare database plans and timing on representative data. |

## 1. Preserve the delivery result when stopping a worker

`internal/controllers/delivery.go:253–292` · `API.work`

A claimed job gets a one-minute lease. The provider call has a 20-second timeout. The acknowledgement originally reused the worker context. If shutdown cancels that context just as a provider accepts a send, MongoDB may never record the outcome. When the lease expires, the same job can become eligible again.

**Before**

```go
_, err = coll.UpdateOne(ctx, M{"_id": j.ID, "lease": lease}, M{"$set": set, "$unset": unset})
if err != nil {
	log.Print("Delivery lease update failed")
}
```

**Proposed**

```go
// Finish the lease write even when shutdown cancels the worker after a send.
ack, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
defer stop()
result, err := coll.UpdateOne(ack, M{"_id": j.ID, "lease": lease}, M{"$set": set, "$unset": unset})
if err != nil {
	log.Print("Delivery lease update failed")
} else if result.MatchedCount == 0 {
	log.Print("Delivery lease changed before acknowledgement")
}
```

Keep the job and lease match. Give only the final write a fresh three-second deadline and log an unmatched lease without including the job body. [Go context cancellation](https://pkg.go.dev/context#WithoutCancel) explains why the independent deadline matters.

**Evidence.** The revised integration fixture cancels the worker as a mocked Expo response returns, verifies the stored receipt, then processes that receipt. A process crash between provider acceptance and persistence can still result in a duplicate. Track expired leases, failed writes, oldest pending job and terminal failures. This approach cannot guarantee exactly-once external delivery.

## 2. Show when the first mail retry is pending

`internal/controllers/support.go:186–end` · `API.ContactStatus`

The first claim increments the attempt count to one. After an unsuccessful send, the worker removes its lease and schedules the next attempt. The previous status check waits until the second claim to report a retry. The proposed projection also reads `lease` as a nullable object ID.

**Before**

```go
} else if row.Attempts > 1 {
	status = "retrying"
}
```

**Proposed**

```go
} else if row.Attempts > 1 || (row.Attempts == 1 && row.Lease == nil) {
	status = "retrying"
}
```

| Job state | Client feedback |
|---|---|
| Unclaimed or first send in flight | queued |
| First failed attempt released, or another attempt pending | retrying |
| Terminal failure flag false | accepted |
| Terminal failure flag true | failed |

The test covers all four states and the first active lease. Provider acceptance does not establish inbox placement. Keep the mobile delayed-delivery message and avoid asking the customer to submit twice.

## 3. Fetch only the fields used by each read

`internal/controllers/auth.go:35–50,66–68` and `internal/controllers/profile.go:186–207`

Authentication needs the session owner and an existence check. Session restoration uses the profile fields below. Badge computation needs points, streak and account creation time. Add inclusion projections on those reads. The member type already excludes passwords from JSON. The benefit is less data returned from the database and decoded in the application.

**Before**

```go
case "session":
	e := users.FindOne(ctx, M{"_id": id}).Decode(&user)
	return M{"user": user}, e
```

**Proposed**

```go
case "session":
	e := users.FindOne(ctx, M{"_id": id}, options.FindOne().SetProjection(M{"name": 1, "username": 1, "email": 1, "role": 1, "image": 1})).Decode(&user)
	return M{"user": user}, e
```

The comparison and password update paths retain their required fields. The revised suite covers password change, old session expiry through revocation, replacement session, logout and profile responses. No production latency gain was measured.

## 4. Keep diagnostics independent of request contents

`internal/controllers/http.go:105–123` and `internal/routes/routes.go:12–17`

Keep the current short error responses. Record a structured event for service failures and a separate recovery event for Gin panics. Use the route template and an allowlist of fields. Avoid request bodies, raw URLs, auth headers, contact addresses, provider errors and panic values. See [OWASP logging guidance](https://cheatsheetseries.owasp.org/cheatsheets/Logging_Cheat_Sheet.html).

**Before**

```go
c.JSON(p.status, M{"error": p.message})
```

**Proposed**

```go
if p.status >= 500 {
	slog.Warn("request unavailable", "route", c.FullPath(), "method", r.Method, "status", p.status, "timeout", errors.Is(err, context.DeadlineExceeded))
}
c.JSON(p.status, M{"error": p.message})
```

The log fixture verifies that the template is present and a sample query value is absent. Review platform access logs and retention separately. Sample repetitive errors if volume warrants it.

## 5. Make browser preview origins explicit

`internal/middleware/http.go:18–38`, `scripts/start-local.ps1` and `scripts/start-android.ps1`

The middleware starts with four loopback origins in every environment. The proposal starts with an empty set and adds configured origins. The local launchers supply loopback preview origins on 8081 and 8082 and restore the previous setting afterwards.

**Before**

```go
allowed := map[string]bool{"http://localhost:8081": true, "http://127.0.0.1:8081": true, "http://localhost:8082": true, "http://127.0.0.1:8082": true}
for _, o := range strings.Split(origins, ",") {
	allowed[strings.TrimSpace(o)] = true
}
```

**Proposed**

```go
allowed := map[string]bool{}
for _, o := range strings.Split(origins, ",") {
	if origin := strings.TrimSpace(o); origin != "" {
		allowed[origin] = true
	}
}
```

**Compatibility.** When running Go directly, configure the exact Expo web origins. Review required browser origins before deploying. Native clients continue to use their normal session and Google return controls. CORS is a [browser response-sharing policy](https://developer.mozilla.org/en-US/docs/Web/HTTP/Guides/CORS). It is separate from OAuth return validation and authorization. The tests cover requests with and without an Origin, configured previews and preflights.

## 6. Make listener selection and shutdown predictable

`cmd/api/main.go:27–48,91–end`

The launcher currently reads LISTEN_ADDR and falls back to loopback port 4100. Preserve explicit addresses, then use a valid platform PORT if present. The local PowerShell launcher still selects loopback port 3000. [Render documents its port convention](https://render.com/docs/web-services).

**Before**

```go
addr := os.Getenv("LISTEN_ADDR")
if addr == "" {
	addr = "127.0.0.1:4100"
}
```

**Proposed**

```go
func listenAddress(addr, port string) (string, error) {
	if addr != "" {
		return addr, nil
	}
	if port == "" {
		return "127.0.0.1:4100", nil
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", errors.New("invalid PORT")
	}
	return net.JoinHostPort("0.0.0.0", strconv.Itoa(n)), nil
}
```

**Deployment decision.** With PORT alone, the proposal binds to all IPv4 interfaces. Pin LISTEN_ADDR on local machines that inherit a PORT value. Verify the provider callback and payment return settings whenever changing the address. No platform setting was changed in this review.

The proposed shutdown reports a failed ten-second HTTP drain and closes remaining connections. It also sets a five-second deadline for the final database disconnect. Preserve the existing waits for the shutdown goroutine and workers.

**Before**

```go
_ = server.Shutdown(drain)
```

**Proposed**

```go
if err := server.Shutdown(drain); err != nil {
	log.Print("HTTP drain incomplete, closing remaining connections")
	if closeErr := server.Close(); closeErr != nil {
		log.Print("HTTP close incomplete")
	}
}
```

The HTTP request budget is 25 seconds, so a ten-second drain can cut off long requests. Reconcile the deadlines with the platform termination window in staging. The address helper was tested. Full process termination was not exercised. See [Go HTTP shutdown](https://pkg.go.dev/net/http#Server.Shutdown).

## 7. Keep equal scores and timestamps in a stable order

`internal/controllers/polls.go:30,163–173`, `discussions.go:51–54`, `collections.go:139`, `social.go:159`, `schedule.go:63`, `moderation.go:30`, `library.go:190` and `reviews.go:447`

The review feed already includes a unique secondary sort field. Carry the pattern to the other list queries with ordered BSON. Preserve the pinned flag for discussions and chronological ordering for replies. The leaderboard illustrates the change. See [MongoDB sorting behavior](https://www.mongodb.com/docs/manual/reference/method/cursor.sort/).

**Before**

```go
opt.SetProjection(M{"username": 1, "image": 1, "name": 1, "points": 1, "level": 1}).SetSort(M{"points": -1})
```

**Proposed**

```go
opt.SetProjection(M{"username": 1, "image": 1, "name": 1, "points": 1, "level": 1}).SetSort(bson.D{{Key: "points", Value: -1}, {Key: "_id", Value: -1}})
```

The fixture inserts 21 equally ranked members and checks two pages. On changing data, offset pagination can still shift when items move between reads. Consider cursor pagination separately. Inspect query plans for points plus ID, creation time plus ID and region plus availability time plus ID before adding indexes. The proposal contains no index migration.

## 8. Stop scheduling catalog work after cancellation

`internal/services/catalog.go:42–112`, `regional.go:13–58` and `internal/controllers/delivery.go:104–127`

Check cancellation before starting another catalog call or scheduling another regional item. Propagate cancellation after outstanding workers finish. Shared upstream requests keep their own deadlines so one phone disconnecting does not cancel results another phone is waiting for.

**Before**

```go
for index, item := range items {
	group.Go(func() error {
```

**Proposed**

```go
for index, item := range items {
	if ctx.Err() != nil {
		break
	}
	group.Go(func() error {
```

Regional tests cover digital release dates, ordering and a pre-cancelled request. The proposal also aligns the default catalog and Expo HTTP clients with Stripe and Gemini by making redirect handling explicit. Injected clients retain their own policy. Confirm upstream behavior in staging because a provider redirect will now surface as a non-success response.

**Before**

```go
client = &http.Client{Timeout: 10 * time.Second}
```

**Proposed**

```go
client = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
```

## 9. Shorten the profile progress path

`internal/controllers/account.go:157–208`

The progress response only uses the member, activity counts and badges. Move it before the unused preference read. Run the four independent counts with a shared child context and at most three concurrent operations, then calculate badges. Keep the profile and settings preference reads.

**Before**

```go
case "/api/user/progress":
	stats := M{}
	for key, coll := range map[string]string{"totalReviews": "Review", "totalVerdicts": "Verdict", "totalQuizzes": "QuizAttempt", "totalDiscussions": "Discussion"} {
		n, e := a.DB.Collection(coll).CountDocuments(ctx, M{"userId": id})
		if e != nil {
			return nil, e
		}
		stats[key] = n
	}
```

**Proposed**

```go
if r.URL.Path == "/api/user/progress" {
	stats := M{}
	var mu sync.Mutex
	g, child := errgroup.WithContext(ctx)
	g.SetLimit(3)
	for key, coll := range map[string]string{"totalReviews": "Review", "totalVerdicts": "Verdict", "totalQuizzes": "QuizAttempt", "totalDiscussions": "Discussion"} {
		g.Go(func() error {
			n, e := a.DB.Collection(coll).CountDocuments(child, M{"userId": id})
			if e != nil {
				return e
			}
			mu.Lock()
			stats[key] = n
			mu.Unlock()
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
```

The integration request and race checks passed. The proposed branch removes one preference read per request. Compare p50 and p95 latency, pool wait time and database CPU before rollout. The database client has a pool limit of 30, so a per-request concurrency limit of three is still a workload decision.

## Current controls and follow-up checks

| Area | Evidence in this snapshot | Operational follow-up |
|---|---|---|
| Sessions and OAuth | The server checks expiry and rotates mobile sessions on password changes. Google uses state, nonce, PKCE and a separate ticket and proof. Local tests cover handoff and return configuration. | Verify real browser return, account recovery and sign-out behavior on a staging device. Confirm the live client registration separately. |
| Reviews and moderation | Fixture accounts exercise privacy settings, reviews, moderation, polls, collections and replies. Engagement reads use aggregation. | Maintain a role-by-route acceptance matrix. Route registration alone cannot establish authorization behavior. |
| Stripe | The handler validates webhook payloads. Confirmation stores by checkout ID and enqueues mail inside a transaction. Tests combine repeated events with browser confirmation. | Confirm mode separation and delayed payment reconciliation. [Stripe webhook guidance](https://docs.stripe.com/webhooks) covers duplicate delivery and event ordering. |
| Push and contact | Reminder jobs have deterministic IDs. The worker checks session, preferences and reminder state. Expo and FCM responses use fixtures. | Check an opt-in, opt-out and device receipt in staging. Monitor provider acceptance separately from a notification appearing. |
| AI and quizzes | Catalog and Gemini calls have bounds and timeouts. AI ranking validates indices. Quiz generation requires five questions and scoring happens on the server. | Review prompt minimization, retention, provider budget and fallback rate. Check actual recommendation quality independently. |
| Persistence and configuration | Transactions, optional index initialization and TTL definitions for OAuth attempts and delivery jobs are present. The real environment file is ignored and absent from the current index. | Confirm effective database permissions, indexes, backups, restores, signing and secret rotation responsibilities. Keep expiry checks because [MongoDB TTL cleanup can lag](https://www.mongodb.com/docs/manual/core/index-ttl/). |
| Traffic and capacity | The wrapper bounds request bodies and request duration. Middleware uses separate general, authentication and expensive-operation budgets, with local peer addresses and in-memory state. | Confirm effective client identity at the deployed ingress and capacity across replicas. Review proxy settings with the hosting provider before changing address handling. |

## Release plan

1. Preserve existing local edits. Check the proposed patch against the same snapshot with `git apply --check docs/flickmate-go-proposed.patch`. This command only checks applicability.
2. Take delivery correctness and read minimization first. Keep the provider fixtures. Confirm that the client displays all four contact states.
3. Validate the explicit browser origins, listener and callbacks in staging. Exercise a graceful restart, active worker cancellation and Stripe test-mode reconciliation.
4. Compare plans and timing on realistic data before changing database indexes or concurrency. Monitor queue age, service error rates and database wait time.
5. Release in small reviewed changes. Retain the prior binary and matching settings for rollback. Keep existing delivery receipts intact.

No commit, push, deployment or production data change was made. The full diff contains all proposed code and test changes. The examples above are excerpts.
