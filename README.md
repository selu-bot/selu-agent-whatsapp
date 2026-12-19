# WhatsApp skill for Selu

Links a person's own WhatsApp account to their Selu as a linked device, the way WhatsApp Web does. The Selu then sees new messages, can read a chat on request, and can send a text reply after the person has said yes.

**This is not an official WhatsApp integration.** It uses the unofficial linked-device route through [whatsmeow](https://github.com/tulir/whatsmeow). That breaks WhatsApp's terms of service and carries a small but real risk that WhatsApp restricts or bans the account. Every person is told so before they link.

**Status: released, never linked.** The skill is wired to the Selu server's contract for skills that keep a link of their own (private store, one container per person, connect step, "needs connecting again", editable draft, "just do it" per recipient) and was run inside a local Selu with a stand-in in place of WhatsApp. Nothing in this repository has been tested against real WhatsApp: no account was linked and WhatsApp's servers were never contacted. What only a first real link can tell is listed under "Not yet known".

## What it does

| | |
|---|---|
| **Watches** | Direct chats in full, except chats muted or archived in WhatsApp. Groups only where the person is mentioned or answered. A first message from an unknown number only as "someone new wrote", without its text. |
| **Never watches** | Status, channels, broadcast lists, bots, view-once content. Media and voice notes are named (`[image]`), never fetched. |
| **Tells** | One item per burst in a chat, with sender, chat, time and a short excerpt. The full text is fetched on demand. If the person reads or answers on the phone before the burst is reported, nothing is reported. |
| **Reads on request** | A chat, the list of recent chats, a contact or chat by name or number. The last 14 days are kept. |
| **Sends** | A text into a direct chat where the other person has already written (asks first), or into a group the person is a member of (asks every time, and can never be switched to "just do it"). A reply goes only to the chat its message came from. At most 5 messages an hour. |
| **Deletes** | A message the skill itself sent, for everyone, for about two days (asks every time, and can never be switched to "just do it"). The same delete is the Undo of a sent message under "What I did"; a tap there is the person's own word and deletes without a question. |
| **Never does** | Start a chat, post a status, forward, delete other people's messages, join a group, mark anything read, show typing, appear online. |

## Layout

```
agent.yaml, agent.md, agent.de.md      the skill and its instructions
i18n/                                  names, approval texts, the notice
capabilities/whatsapp/manifest.yaml    tools, risk classes, network, kinds, listeners
capabilities/whatsapp/container/       the image (Go)
  cmd/server        the gRPC server
  cmd/probe         calls a tool of a running container
  cmd/standin       the server with the stand-in link, for trying it inside a Selu
  internal/contract where the skill meets the server's contract: store key, connect step, link gone, recipient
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
| The connect step waits for a code from WhatsApp for | 22 s | `WA_PAIR_WAIT_S` |
| Name under Linked devices | `Chrome (Linux)` | `WA_DEVICE_NAME` |
| Excerpt in an item | 160 characters | `WA_EXCERPT_LEN` |
| Group messages kept for reading | yes | `WA_STORE_GROUP_MESSAGES` |

After a temporary ban the skill never connects again by itself, only when the person asks; that is not a setting.

If the device name changes, change it in the notice in `i18n/*.yaml` too; a test compares them.

## How it meets the server

| | |
|---|---|
| **Store** | `store.enabled`: a volume per person at `/store`. The key comes with every call in `context_json.store.key`, never at start and never in the environment, so the database is opened by the first call that brings it. It is SQLite encrypted with a key derived from that key. |
| **Container** | `sharing.mode: person`: chat, the Selu's own looks and the three listener streams reach one process, which holds the one connection WhatsApp allows. A call with another person's key is refused. |
| **Linking** | `connect.tool: link_account`, which the model never sees. `start` shows the notice and the field for the phone number (or is done at once if the link is still there); `submit` asks WhatsApp for a pairing code; `poll` never contacts WhatsApp and answers the same step while nothing changed; `refresh` gets another code; `cancel` gives up a link that is not made; `disconnect` removes the linked device at WhatsApp before the server wipes the store. A code that ran out closes its login connection by itself, and the attempt is forgotten after 20 minutes. |
| **Link gone** | Every tool and every listener stream answers with the reserved key `needs_connecting` (reason, a sentence in English and German, and `until` while a temporary ban runs). The server then stops calling and shows one card. |
| **Asking** | Both send tools declare `draft` (the text can be changed, what it answers is shown) and `recipient` (`chat_id`, `chat_name`). Direct chats can earn "just do it" per contact. The group tool is `destructive`, rules out every recipient (`never: ["*"]`) and says `recipient.never: true` in each result. `delete_sent_message` declares `recipient` too, with the message as key and `never: ["*"]`: it asks every time, earns nothing, and an allowance for sending to a contact does not reach it (allowances are kept per tool and key). |
| **Listeners** | Three, one per kind, because a listener emits one kind. They share the person's container and count once against the Selu's ceiling. |

Since the server asks for every tool that declares `recipient` whatever is set (independence level, a policy of Allow by the person or the administrator), none of the three can be switched to run unasked; the policy screen offers only "Ask me first" and "Block" for them. An Undo the person taps is not a model's call: the server runs the tool the send result named without a policy check.

## Testing

```sh
scripts/test.sh
```

Runs `gofmt`, `go vet` and every test in a Go container. The WhatsApp link is a stand-in (`internal/link/linktest`); the store is the real encrypted one in a temporary directory. No account, no connection to WhatsApp.

### Inside a Selu, without an account

A Selu installs skills from a catalogue entry, an archive over HTTP and an image it can pull. To try the whole skill in a local Selu without WhatsApp, build the stand-in image, which is the same server with the tests' stand-in link and can't reach WhatsApp at all:

```sh
docker run -d --name registry -p 127.0.0.1:5001:5000 registry:2
docker build --target standin -t localhost:5001/selu-cap-whatsapp:standin capabilities/whatsapp/container
docker push localhost:5001/selu-cap-whatsapp:standin
# in a copy of the package: image: localhost:5001/selu-cap-whatsapp:standin
COPYFILE_DISABLE=1 tar czf whatsapp.tar.gz agent.yaml agent.md agent.*.md i18n capabilities   # without capabilities/*/container
# serve the archive over HTTP and POST the entry to /api/v1/agents/install
```

Then connect under "What I can do" with any number, and tell the stand-in what WhatsApp would do:

```sh
docker exec <container> sh -c 'echo pair > /tmp/standin'              # the phone accepted the code
docker exec <container> sh -c 'echo "message Hello" > /tmp/standin'   # Anna writes
docker exec <container> sh -c 'echo "group Hello" > /tmp/standin'     # a mention in a group
docker exec <container> sh -c 'echo logout > /tmp/standin'            # removed on the phone
```

The released image has no stand-in in it. Do not submit a real number to a container of the released image unless you mean to link that account.

## Not yet known

Only a first real link will tell:

- whether WhatsApp accepts the pairing by code for the device name `Chrome (Linux)` and this version of the library;
- whether WhatsApp asks for a passkey, which this skill can't answer;
- whether the hosts WhatsApp names for the history it sends after linking are all under `*.whatsapp.net` (the library connects to `web.whatsapp.com` and to whatever media hosts WhatsApp names; the allowlist has these two);
- how much memory the history sync needs against the 192 MB limit;
- whether names of contacts and groups arrive as the skill expects, and what a `@lid` chat looks like in practice;
- what WhatsApp really sends when the device is removed on the phone, and whether "removed at WhatsApp" works on disconnect;
- whether error 463 appears for a reply into a chat where the other side wrote first.

## The library

whatsmeow is pinned to one commit in `go.mod` (6986d8707c02, 16 Dec 2026). WhatsApp changes its protocol often and the library follows within days, so the pin has to move regularly: update it, run the tests, rebuild. The tests in `internal/wa` use the library's own types and fail if a mapping the skill relies on changes (logged out, phone gone, banned, error 463).

## Releasing

As for the other skills: a tag `v*` runs the tests, builds and pushes `ghcr.io/selu-bot/selu-cap-whatsapp:<version>` for `linux/amd64` and `linux/arm64`, and attaches `agent.tar.gz` to a release. The catalogue on selu.bot lists a skill once its repository was submitted there and approved; after that each release reaches it through the webhook (repository secrets `SELU_WEBHOOK_URL` and `SELU_WEBHOOK_TOKEN`).
