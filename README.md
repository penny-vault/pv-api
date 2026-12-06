# pv-api

## Deployment

### Running with the Docker runner

pvapi can execute every backtest inside a one-shot Docker container for
sandboxing. Set `runner.mode = "docker"` in `pvapi.toml` (or
`PVAPI_RUNNER_MODE=docker`). The next strategy-sync tick (within
`strategy.registry_sync_interval`) will rebuild every official strategy as
a Docker image; restart pvapi to force an immediate tick.

Two deployment shapes work:

**1. pvapi on a host with Docker installed.** Leave
`runner.docker.snapshots_host_path` empty. The runner bind-mounts
`backtest.snapshots_dir` directly; nothing else to configure.

**2. pvapi itself running in Docker.** Mount the Docker socket into pvapi
(`-v /var/run/docker.sock:/var/run/docker.sock`) so it can drive the host
daemon. Mount the host snapshots directory into pvapi **at the same
in-container path** as `backtest.snapshots_dir` — e.g. `-v
/srv/pvapi/snapshots:/var/lib/pvapi/snapshots`. Set
`runner.docker.snapshots_host_path = "/srv/pvapi/snapshots"` so pvapi
passes the host path (not its own container-local view) to the Docker
daemon in the strategy container's bind mount.

Mounting the Docker socket gives pvapi the ability to run arbitrary
containers on the host. This is the same privilege any CI runner receives;
treat pvapi's host accordingly.

Per-container resource limits come from `[runner.docker]`:

- `cpu_limit` in cores (0 = unlimited)
- `memory_limit` as a go-units string (`512Mi`, `1Gi`; empty = unlimited)
- `build_timeout` — max wall-clock for one `git clone` + `docker build`
### Push notifications (native apps)

pvapi sends APNs push notifications to the iOS, iPadOS and macOS apps using
token-based authentication. Configure it in `pvapi.toml`:

```toml
[push.apns]
key_file  = "/run/secrets/AuthKey_ABC123DEFG.p8"  # .p8 key from Apple
key_id    = "ABC123DEFG"
team_id   = "TEAM123456"
bundle_id = "com.pennyvault.app"
# production_host = "https://api.push.apple.com"          (default)
# sandbox_host    = "https://api.sandbox.push.apple.com"  (default)
# workers         = 2                                     (default)
```

Or set the matching environment variables: `PVAPI_PUSH_APNS_KEY_FILE`,
`PVAPI_PUSH_APNS_KEY_ID`, `PVAPI_PUSH_APNS_TEAM_ID`,
`PVAPI_PUSH_APNS_BUNDLE_ID`, `PVAPI_PUSH_APNS_PRODUCTION_HOST`,
`PVAPI_PUSH_APNS_SANDBOX_HOST`, `PVAPI_PUSH_APNS_WORKERS`.

- With none of `key_file`, `key_id`, `team_id` and `bundle_id` set, push is
  off. Device registration and notification preferences still work.
- With only some of them set, or a key file that is not a P-256 `.p8` key,
  pvapi refuses to start.
- Each device is sent to the host for the environment it registered with
  (`sandbox` or `production`). One key works for both.
- `bundle_id` is the APNs topic for every device. That works because the
  apps are one multiplatform target; a separate Mac target would need a
  topic per platform.

Each send is logged as `push: send` with the owner, portfolio, kind, APNs
ID, status and the last 8 characters of the device token.

### Auth0 for the native apps

The native apps sign in through their own Auth0 application and call the API
with the same audience as the web app. pvapi checks the issuer, audience,
signature and expiry, not which client a token was issued to, so no pvapi
change is needed. In Auth0:

1. Create an application of type **Native**. PKCE is required for Native
   applications by default.
2. Use HTTPS callbacks through Associated Domains, which another app cannot
   hijack by registering the same URL scheme:
   - In the application's *Advanced Settings > Device Settings*, set the
     Apple Team ID and the App Bundle Identifier. Auth0 then serves the
     `apple-app-site-association` file for the tenant domain.
   - Add `webcredentials:penny-vault.us.auth0.com` to the app's Associated
     Domains entitlement.
   - Allowed callback and logout URLs (Auth0.swift's `useHTTPS()` format,
     iOS 17.4+ / macOS 14.4+):
     - `https://penny-vault.us.auth0.com/ios/{bundleId}/callback`
     - `https://penny-vault.us.auth0.com/macos/{bundleId}/callback`
   - Development builds without the entitlement can use the custom-scheme
     form, `{bundleId}://penny-vault.us.auth0.com/{ios|macos}/{bundleId}/callback`.
     Keep those URLs off the production application if possible.
3. Request the audience `https://api.pennyvault.com/v1`, the same as the web
   app.
4. On the API, enable **Allow Offline Access**; on the Native application,
   enable **Refresh Token Rotation**, so the apps can stay signed in with
   `offline_access`.
5. If the API's *Application Access* settings restrict which applications
   may get user tokens for it, authorize the Native application there.
