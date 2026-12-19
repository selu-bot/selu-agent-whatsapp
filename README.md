# WhatsApp skill for Selu

Links a person's own WhatsApp account to their Selu as a linked device, the way WhatsApp Web does. The Selu then sees new messages, can read a chat on request, and can send a text reply after the person has said yes.

**This is not an official WhatsApp integration.** It uses the unofficial linked-device route through [whatsmeow](https://github.com/tulir/whatsmeow). That breaks WhatsApp's terms of service and carries a small but real risk that WhatsApp restricts or bans the account. Every person is told so before they link.

**Status: not released, and it can't run yet.** The skill needs seven additions to the Selu server's skill contract that were being built while it was written. Everything the skill assumes about them is in one file, `capabilities/whatsapp/container/internal/contract/contract.go`, and in the block marked `FUTURE CONTRACT` at the end of `manifest.yaml`. Nothing in this repository has been tested against real WhatsApp: no account was linked and WhatsApp's servers were never contacted.

## What it does

| | |
|---|---|
| **Watches** | Direct chats in full, except chats muted or archived in WhatsApp. Groups only where the person is mentioned or answered. A first message from an unknown number only as "someone new wrote", without its text. |
| **Never watches** | Status, channels, broadcast lists, bots, view-once content. Media and voice notes are named (`[image]`), never fetched. |
| **Tells** | One item per burst in a chat, with sender, chat, time and a short excerpt. The full text is fetched on demand. If the person reads or answers on the phone before the burst is reported, nothing is reported. |
| **Reads on request** | A chat, the list of recent chats, a contact or chat by name or number. The last 14 days are kept. |
| **Sends** | A text into a direct chat where the other person has already written (asks first), or into a group the person is a member of (asks every time, and can never be switched to "just do it"). A reply goes only to the chat its message came from. At most 5 messages an hour. Undo is "delete for everyone". |
| **Never does** | Start a chat, post a status, forward, delete other people's messages, join a group, mark anything read, show typing, appear online. |

## Layout

```
agent.yaml, agent.md, agent.de.md      the skill and its instructions
i18n/                                  names, approval texts, the notice
capabilities/whatsapp/manifest.yaml    tools, risk classes, network, kinds, listeners
capabilities/whatsapp/container/       the image (Go)
  cmd/server        the gRPC server
  cmd/probe         calls a tool of a running container
  internal/contract the adapter to the future server contract (A1 to A7)
  internal/config   every product choice, each with a WA_* variable
  internal/rules    the decisions, as plain functions
  internal/session  one person's link as the tools see it
  internal/store    the encrypted store
  internal/link     the link as an interface; linktest is its stand-in
  internal/wa       the link on whatsmeow, the only package that knows the library
```

## Product choices

All in `internal/config/config.go`, each overridable with an environment variable in the Dockerfile.

| Choice | Value | Variable |
|---|---|---|
| Messages kept | 14 days | `WA_WINDOW_DAYS` |
| A burst is reported after the chat was quiet for | 30 s | `WA_COALESCE_QUIET_S` |
| … and at the latest after | 120 s | `WA_COALESCE_MAX_S` |
| Replayed messages older than this are not news | 24 h | `WA_REPORT_MAX_AGE_H` |
| Messages sent per hour | 5 | `WA_SEND_LIMIT_PER_HOUR` |
| Undo offered for | 48 h | `WA_REVOKE_WINDOW_H` |
| A pairing code is good for | 160 s | `WA_PAIR_CODE_TTL_S` |
| Name under Linked devices | `Chrome (Linux)` | `WA_DEVICE_NAME` |
| Excerpt in an item | 160 characters | `WA_EXCERPT_LEN` |
| Group messages kept for reading | yes | `WA_STORE_GROUP_MESSAGES` |

After a temporary ban the skill never connects again by itself, only when the person asks; that is not a setting.

If the device name changes, change it in the notice in `i18n/*.yaml` too; a test compares them.

## Testing

```sh
scripts/test.sh
```

Runs `gofmt`, `go vet` and every test in a Go container. The WhatsApp link is a stand-in (`internal/link/linktest`); the store is the real encrypted one in a temporary directory. No account, no connection to WhatsApp.

To try the image by hand, without network:

```sh
docker build -t selu-cap-whatsapp:local capabilities/whatsapp/container
docker run -d --name wa --network none --read-only --tmpfs /tmp:size=64m,noexec \
  --user 1000:1000 --cap-drop ALL --security-opt no-new-privileges \
  --memory 192m --cpus 0.5 --pids-limit 64 -v wa-store:/store selu-cap-whatsapp:local
docker exec wa /probe -tool about
docker exec wa /probe -tool link_status -config '{"SELU_STORE_KEY":"any-text-of-16-characters-or-more"}'
```

Do not call `link_start` with a real number from a container that has network access unless you mean to link that account.

## The library

whatsmeow is pinned to one commit in `go.mod` (6986d8707c02, 16 Dec 2026). WhatsApp changes its protocol often and the library follows within days, so the pin has to move regularly: update it, run the tests, rebuild. The tests in `internal/wa` use the library's own types and fail if a mapping the skill relies on changes (logged out, phone gone, banned, error 463).

## Releasing

Not yet: see Status. The workflow is the same as for the other skills. A tag `v*` runs the tests, builds and pushes the image for `linux/amd64` and `linux/arm64`, and attaches `agent.tar.gz` to a release.
