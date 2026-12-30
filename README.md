# FlickMate Go

Standalone JSON backend for the FlickMate React Native app. The server uses [Gin](https://gin-gonic.com/en/docs/), the official MongoDB Go driver and TMDB. No JavaScript runtime, Next.js checkout, Express service, Prisma generation or frontend build is required.

## Run locally

Use Go 1.26.10 or newer and a MongoDB replica set. The Go command can download the module's toolchain when automatic toolchain selection is enabled.

On Windows, run `./scripts/start-local.ps1` for the backend alone after the one-time replica setup below. It starts MongoDB if needed, uses the local flickmate_go database and binds the API to [127.0.0.1:3000](http://127.0.0.1:3000/health) alongside the Google callback. Ctrl+C stops the API and leaves MongoDB running. Live Stripe payments are disabled. Pass `-EnableDelivery` only when you want the configured email and push workers to process local jobs. The script leaves .env unchanged.

1. On a fresh checkout, copy `.env.example` to `.env` and set TMDB_API_KEY. Keep this file private. Check DATABASE_URL before starting. On Windows, use `./scripts/start-android.ps1` to explicitly select the local replica, forward USB ports and enable push for device testing. Stop an existing API first.
2. Supply a MongoDB replica set URI with a database name. For a new local instance, run the commands below. The initial setup needs mongod and mongosh. Transactions are used for account, library, review and poll changes.
3. Run `go run ./cmd/api`. Visit [health](http://localhost:4100/health) and [readiness](http://localhost:4100/ready). Verify the upstream catalog with [the weekly shelf](http://localhost:4100/api/catalog?name=week).
4. From the separate flickmate-mobile directory run `npm start -- --go --lan --port 8082`. Leave EXPO_PUBLIC_API_URL empty to use local development discovery.

### Local MongoDB

The workspace's local instance uses the directory .local/mongo and the replica set flickmate. To start it again on Windows, run `./scripts/start-mongo.ps1` in PowerShell. It accepts -MongoD with a path to mongod.exe or uses the local cached executable or PATH. To manually start it elsewhere, run the following commands in the project directory.

```sh
mkdir -p .local/mongo
mongod --bind_ip 127.0.0.1 --port 27018 --dbpath .local/mongo --replSet flickmate
```

Only for a new database directory, initialize the replica set from another terminal.

```sh
mongosh --port 27018 --eval 'rs.initiate({_id:"flickmate",members:[{_id:0,host:"127.0.0.1:27018"}]})'
```

### Configuration

| Variable | Purpose |
| --- | --- |
| LISTEN_ADDR | Explicit LISTEN_ADDR takes precedence. With only PORT set, the service listens on all IPv4 interfaces on that port. With neither set, it uses 127.0.0.1:4100. Use 0.0.0.0:4100 only for a trusted development LAN. |
| DATABASE_URL | MongoDB database with replica set support. No production credentials are required for development. |
| INIT_INDEXES | Set true only on a fresh local database. Leave off for an existing Prisma database. |
| TMDB_API_KEY | Server-side TMDB API key or read token. |
| ALLOWED_ORIGINS | Exact comma-separated browser origins. Empty grants no cross-origin browser access. The local PowerShell launchers enable loopback previews on 8081 and 8082. For a direct local Go launch, set the preview origins explicitly. |

See [provider setup](docs/migration.md#provider-setup) for Google, Stripe, SMTP, Gemini and push. Keep provider settings in the server environment.

### Checks

```powershell
go vet ./...
go test ./...
$env:FLICKMATE_LOCAL_TEST='1'
go test -count=1 -v ./...
```

The integration suite creates a temporary database with a random name on 127.0.0.1:27018, runs real HTTP handler and MongoDB transaction tests, and drops only that test database. It uses a fixture for TMDB. The test never uses DATABASE_URL.

## Structure

- `cmd/api` loads configuration and handles startup and shutdown.
- `internal/routes` maps HTTP verbs and paths to controller methods and access levels.
- `internal/controllers` implements mobile requests, member operations and JSON responses by domain.
- `internal/services` handles TMDB, catalog normalization, caching and recommendation filters and optional Gemini ranking. Independent upstream calls use bounded goroutines. Concurrent requests for the same cached catalog item share a fetch.
- `internal/repository` provides MongoDB connections, indexes, queries and transaction helpers.
- `internal/middleware` applies browser origins, response headers and local rate limits.

See [migration notes](docs/migration.md) for API contracts, feature gaps and deployment considerations.
