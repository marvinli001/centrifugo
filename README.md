# Centrifugo · WordPress room

This fork adds `centrifugo wp-chat` to [Centrifugo v6.10.6](https://github.com/centrifugal/centrifugo/releases/tag/v6.10.6). Install the [WordPress plugin](https://github.com/marvinli001/centrifugo-wordpress) for the UI and identity issuer. Apache-2.0. See [upstream README](UPSTREAM.md) for ordinary Centrifugo usage.

## Deploy

Clone the wordpress branch. Create a private .env file, for example on a clean checkout:

```sh
umask 077
(
  set -C
  {
    echo WP_ORIGIN=https://www.example.org
    echo WP_CHAT_SECRET="$(openssl rand -hex 32)"
    echo POSTGRES_PASSWORD="$(openssl rand -hex 24)"
  } > .env
)
docker compose -f compose.chat.yml up -d --build
curl --fail http://127.0.0.1:8000/health
```

Replace WP_ORIGIN with the exact origin used by WordPress home_url, without a path or trailing slash. Use the same WP_CHAT_SECRET in wp-config.php. One site per deployment. Terminate TLS on your reverse proxy, set WP_CHAT_URL to the public HTTPS origin of this service in WordPress, and preserve the Origin and Authorization headers. Do not enable shared caching. Example Caddy configuration:

```caddy
chat.example.org {
    reverse_proxy 127.0.0.1:8000
}
```

Alternatively download the Linux amd64 binary from a **wp-v** release, make it executable and run `./centrifugo wp-chat` with WP_ORIGIN, WP_CHAT_SECRET and DATABASE_URL. Use a dedicated PostgreSQL database with schema creation privileges, TLS for remote database connections, and a separate database backup policy. The service listens on port 8000. Restrict ingress to the proxy. Only loopback sites may use HTTP for local development.

## Behavior

This mode starts a dedicated Centrifuge node using the same realtime engine as the upstream binary. It deliberately bypasses the generic CLI configuration, admin UI, server API and arbitrary channels. Use a single replica. PostgreSQL holds durable state. WebSocket fan-out and write sequencing are local to the process.

* WordPress signs a two-minute HS256 JWT. The server requires a matching issuer, audience, numeric subject and expiration. WordPress credentials and WordPress database access are never required. Keep secrets isolated from browser code and logs.
* Clients connect to /connection/websocket and receive the single server-side subscription global. Clients cannot publish directly, initiate conversations or choose recipients. Authenticated HTTP operations under /v1 handle history, moderation and posting. All posts are plain text, including emoji, up to 500 code points. The service never handles media or resolves links.
* New accounts wait 10 seconds between messages for their first day. Others wait 2 seconds. Administrators can pin one post, revoke messages, moderate reports, ban, mute for 10 minutes or lock the room. Site blocks use a separate wp-access audience and survive chat unbans.
* History is filtered to 30 days and purged hourly. Reports, pins and references expire with the message. User IDs, display names, restrictions and last-send timestamps remain in chat_users. Manage retention of database backups separately. Configure reverse proxy rate and connection limits for your traffic.

## Verify

With Go matching go.mod and a **fresh throwaway PostgreSQL database**, set CHAT_TEST_DATABASE to its connection URI. Run `go test -v ./internal/wpchat` and `go build .`. Integration tests create persistent rows in that disposable database. The paired plugin repository runs WordPress browser integration tests.

### Daily message limits

Administrators set a per-account default and UID exceptions in the WordPress room. Zero is unlimited, including an explicit zero override. Removing an override restores the room rule. The quota includes administrators. It resets at midnight in Asia/Shanghai. Only committed posts count, including emoji and replies. Deleting a message does not refund it. The first upgrade counts today's retained messages and starts with no limit. The existing flood control and bans are independent.
