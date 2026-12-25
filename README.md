# WhatsApp skill for Selu

Links a person's own WhatsApp account to their Selu as a linked device, the way WhatsApp Web does. The Selu then sees new messages, can read a chat on request, and can send a text reply, a picture or a file after the person has said yes.

**This is not an official WhatsApp integration.** It uses the unofficial linked-device route through [whatsmeow](https://github.com/tulir/whatsmeow). That breaks WhatsApp's terms of service and carries a small but real risk that WhatsApp restricts or bans the account. Every person is told so before they link.

**Status: linked and in use for text since 24 December 2026; sending a picture or a file (0.1.8) is built and tested against the stand-in only.** The skill is wired to the Selu server's contract for skills that keep a link of their own (private store, one container per person, connect step, "needs connecting again", editable draft, "just do it" per recipient) and was run inside a local Selu with a stand-in in place of WhatsApp. The tests in this repository never contact WhatsApp. What only real use can tell is listed under "Not yet known"; the points there were not gone through one by one after the first link.

## What it does

| | |
|---|---|
| **Watches** | Direct chats in full, except chats muted or archived in WhatsApp. Groups only where the person is mentioned or answered. A first message from an unknown number only as "someone new wrote", without its text. |
| **Never watches** | Status, channels, broadcast lists, bots, view-once content. Media and voice notes are named (`[image]`), never fetched. |
| **Tells** | One item per burst in a chat, with sender, chat, time and a short excerpt. The full text is fetched on demand. If the person reads or answers on the phone before the burst is reported, nothing is reported. |
| **Reads on request** | A chat, the list of recent chats, a contact or chat by name or number. The last 14 days are kept. |
| **Sends** | A text into a direct chat where the other person has already written (asks first), or into a group the person is a member of (asks every time, and can never be switched to "just do it"). A reply goes only to the chat its message came from. At most 5 messages an hour. |
| **Sends pictures and files** | A picture or a file from the conversation (one the Selu generated, one the person attached, one another skill handed over), with an optional text, under the rules of a text: the same chats, the same question, the same limit an hour. JPEG is sent as it is; PNG, WebP and GIF are turned into JPEG (see-through parts on white, of an animation the first frame); anything else, and any picture on request, goes out unchanged as a file. At most 16 MB. No voice messages, videos or stickers are made. |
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
  internal/media    a file made ready: picture or file, JPEG conversion, preview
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
| Largest picture or file sent | 16 MB | `WA_MAX_FILE_MB` |
| Longest text with a picture or file | 1024 characters | `WA_MAX_CAPTION_LEN` |
| Memory a picture may take while it is turned into JPEG | 48 MB (12 megapixels) | `WA_MAX_PICTURE_DECODE_MB` |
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
| **Linking** | `connect.tool: link_account`, which the model never sees. `start` shows the notice and the field for the phone number (or is done at once if the link is still there). `submit` of the number checks it and shows it back in its international form (`+49 171 2345678`), with what was changed in it; WhatsApp is not contacted. The server has no step that only asks yes or no, so the number shown back is an `input` step with one field that is not required: `submit` with it empty is the yes and asks WhatsApp for a pairing code, a number typed into it is shown back in turn. `poll` never contacts WhatsApp and answers the same step while nothing changed; `refresh` gets another code. The code is shown as the 8 characters to type, without a dash. A code that ended unused is not left on the screen: the step becomes the number shown back again, saying whether anything came from the phone for that code (see "When WhatsApp says it didn't work"), and going on with it gets the next code; `cancel` gives up a link that is not made; `disconnect` removes the linked device at WhatsApp before the server wipes the store. A code that ran out closes its login connection by itself, and the attempt is forgotten after 20 minutes. A step that failed carries `reason_code`, the stable word for why, for the server's log. |
| **Link gone** | Every tool and every listener stream answers with the reserved key `needs_connecting` (reason, a sentence in English and German, and `until` while a temporary ban runs). The server then stops calling and shows one card. |
| **Asking** | Both send tools declare `draft` (the text can be changed, what it answers is shown) and `recipient` (`chat_id`, `chat_name`). Direct chats can earn "just do it" per contact. The group tool is `destructive`, rules out every recipient (`never: ["*"]`) and says `recipient.never: true` in each result. `delete_sent_message` declares `recipient` too, with the message as key and `never: ["*"]`: it asks every time, earns nothing, and an allowance for sending to a contact does not reach it (allowances are kept per tool and key). |
| **Files** | `send_file` and `send_group_file` take the file as `attachments: [{artifact_id}]`, the server's own way of handing a file of the conversation to a skill (the mail skills use it too): after the person's yes the server sends the bytes with `UploadInputArtifact` and puts `capability_artifact_id` in the place of the id. The file waits in memory for its call (at most two, at most ten minutes), is never written to the store, and is sent once. Both tools declare `draft` and `recipient` like the text tools, and the group one is `destructive` with `never: ["*"]`; "just do it" is kept per tool, so a contact whose texts are just sent is asked about for a picture until that was earned too. The question shows the tool's name ("Send a picture or file on WhatsApp"), the Selu's sentence and, when a text goes with it, the chat's name and the text; it does not show the picture itself, and without a text the chat's name is only in the Selu's sentence and under the details. A server from before files were handed over passes `artifact_id` on untouched; the tool then fails with `selu_too_old` and says that Selu has to be updated. The server keeps a file of the conversation in memory for six hours and loses it when it restarts; after that it fails the call itself, before the skill is asked. A file larger than the limit is refused by the tool (`file_too_large`), not by the hand-over, because only a tool's own words reach the person. |
| **Listeners** | Three, one per kind, because a listener emits one kind. They share the person's container and count once against the Selu's ceiling. |

Since the server asks for every tool that declares `recipient` whatever is set (independence level, a policy of Allow by the person or the administrator), none of the three can be switched to run unasked; the policy screen offers only "Ask me first" and "Block" for them. An Undo the person taps is not a model's call: the server runs the tool the send result named without a policy check.

## Linking, and reading the log when it fails

**The number.** It needs its country code. A plus sign or `00` in front, spaces, dashes, dots, slashes and brackets are fine. Which digits are a country's own prefix and how long its numbers are comes from the tables of libphonenumber ([nyaruka/phonenumbers](https://github.com/nyaruka/phonenumbers)), for every country.

| Typed | What happens |
|---|---|
| `+49 0171 2345678`, `+49 (0)171 2345678`, `0049 0171 …` | The 0 that is only dialled inside the country is dropped; the number shown back says so. The same for other countries' prefixes (`8` in Russia, `06` in Hungary). Italy's 0 stays: it is part of the number. |
| `0171 2345678` | Refused: no country code. The sentence says how to write it. |
| `171 2345678` | Refused: no country code can be told. |
| `49 171 2345678` | Taken if the first digits are a country code and the rest is a number in use there; the number shown back says which country code was assumed. |
| Too short or too long for its country, an unknown country code, letters | Refused, each with its sentence. |
| A length the country has, in no range in use there (`+49 171 23456`) | Shown back with a warning, not refused: the tables can be behind a country's newest ranges. |

Not caught: a number that exists but is not the person's (a wrong digit that gives another valid number); that is what showing it back is for. WhatsApp's own forms of a few countries' numbers are not known to the skill either: an Argentine mobile number is linked with the `9` after `+54`, a Mexican one without the old `1` after `+52` (which is refused as too long), and some Brazilian accounts are registered without the ninth digit.

**One code at a time.** Every request for a code makes the code before it useless, and so does cancelling or closing the step (the server then says `cancel`, and the skill closes the login connection). Switching to WhatsApp on the same phone does not. The code screen says so, and how long a code is good for.

**When WhatsApp says it didn't work.** The person types the code in WhatsApp, on the same phone as a rule, and WhatsApp answers there; the skill only learns what WhatsApp passes on to the login connection. So it goes by that:

| What came from the phone while the code was good | What the person finds when they come back |
|---|---|
| Nothing | The number shown back again ("No code arrived. Is this your number: …?"): WhatsApp passes on what is typed only for the account the number belongs to, so the number is the first thing to check (WhatsApp shows the account's number under Settings, at the name), then the time. Going on gets a new code; another number can be typed. |
| The code typed, or the phone asking for another code | The number is right. If WhatsApp asked for another code, the new one is shown and says that the last was not taken. If the code ended, the number is shown back with that said ("WhatsApp did not take that code. Get a new one for …?"). |
| The code typed, and no link within 40 s | The attempt fails with `code_entered_no_link` and can be started again. |
| WhatsApp asking for a code "by hand" | The code shown is ended at once and the number is shown back; no code is asked for behind the person's back. |

Nothing here needs the app or the page to stay in front: the server asks the skill every 2 seconds whatever the client does, and a login connection is never reopened by itself, so a code is only ever ended by its time (160 s; WhatsApp itself ended an unused login connection after 210 s when that was measured on 24 December 2026), by cancel, by a new code, or by WhatsApp.

**The log.** Every step of linking writes one line. The lines are also kept in `pairing.log` in the person's private volume, each with its time, because the server removes a container a few minutes after an attempt that did not link and the container's log goes with it; the file starts again at 256 KB and goes when the person disconnects the skill. On the machine the Selu runs on: `docker run --rm -v selu-store-<person's id>-whatsapp:/s:ro alpine cat /s/pairing.log`. `attempt` is the server's name for the attempt (its session, which the server's own log line carries); `login` numbers the login connections the container opened, one per code asked for on a new connection. No line holds the number, a code, a name or a text; a test holds that in place.

```
pairing event=link_started attempt=5f0c8a3e-… state=number_asked
pairing event=number_checked attempt=5f0c8a3e-… result=trunk_prefix_dropped plus=true corrected=false
pairing event=number_confirmed attempt=5f0c8a3e-…
pairing event=code_requested attempt=5f0c8a3e-… login=1 connection=new trigger=submit
pairing event=code_issued attempt=5f0c8a3e-… login=1 valid_s=160
pairing event=code_entry_arrived attempt=5f0c8a3e-… login=1 stage=primary_hello
pairing event=pairing_completed attempt=5f0c8a3e-… login=1
pairing event=connection_closed attempt=5f0c8a3e-… login=1 by=completion
```

| Event | Says |
|---|---|
| `link_started` | The server began an attempt. `state`: `number_asked`, `already_linked`, `stopped_<reason>`. |
| `number_checked` | A number was typed. `result`: `ok`, `trunk_prefix_dropped`, `unusual`, or `refused` with `why` (`no_country_code`, `country_code_not_found`, `country_code_unknown`, `too_short`, `too_long`, `not_a_number`). `corrected=true` when it was typed into the field of the number shown back. |
| `number_confirmed` | The person said yes to the number shown back. |
| `code_requested` | WhatsApp is asked for a code. `connection`: `new` or `same`; `trigger`: `submit`, `refresh` (the person) or `phone` (the phone asked). |
| `code_issued` | WhatsApp gave a code; `valid_s` is how long it is good for. |
| `code_shown_again` | The code there is was shown again; nothing was asked. |
| `code_refresh_asked`, `code_refresh_failed` | The phone asked for another code; it could not be had. |
| `code_entry_arrived` | What the person typed on the phone reached the skill; `stage` is WhatsApp's word. If this line is missing, the phone never got as far as the skill: the number or the code was not the right one, or the code was dead. |
| `pairing_completed` | Linked. |
| `pairing_failed` | The attempt ended; `reason` is the failure code below. |
| `passkey_requested` | WhatsApp wants a passkey, which the skill can't answer. |
| `whatsapp_refused` | WhatsApp refused the request for a code; `status` (400, 429, …) and `text` are its own. |
| `whatsapp_signal` | WhatsApp ended or refused the login connection: `kind` `stream_error`, `failure` or `stream_end`, with its `code`. |
| `cancel_received` | The server said cancel: the person, a new attempt, or the screen being left. |
| `number_shown_again` | A code ended unused and the number is shown back again. `why`: `nothing_came` (nothing came from the phone for it) or `not_taken` (the phone was heard from). |
| `connection_closed` | The login connection was closed. `by`: `cancel`, `new_submit` (a number was submitted again), `new_code_asked`, `expiry`, `completion`, `shutdown`, `whatsapp`, `request_failed`, `unlink`, `link_stopped`. |

The library's own log is written from warnings up, plus the info lines that tell about the connection. Its other info lines are held back: they name the account ("Successfully paired" is written without the number). A test fails when a newer version of the library adds an info line the filter does not know.

**Failure codes** (`reason_code` of a failed step, `reason` of `pairing_failed`): `cancelled`, `code_expired`, `too_many_codes` (429), `whatsapp_refused_<status>` (`whatsapp_refused_400`, …, `whatsapp_refused_unknown`), `whatsapp_unreachable`, `no_login_offer`, `no_code_in_time`, `connection_lost`, `unexpected_answer`, `pairing_unready`, `passkey_required`, `passkey_failed`, `pairing_not_completed`, `code_entered_no_link` (what was typed on the phone arrived and no link followed), and `link_<reason>` for a link WhatsApp stopped (`link_outdated`, `link_temp_banned`, …). WhatsApp answers a refused request with a status and one word and does not say what it refused, so a 400 is reported as a refusal without a cause; the sentence names the two causes that are known, the number and the name of the link.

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

Then connect under "What I can do" with any number that could exist (for example +49 171 2345678), and tell the stand-in what WhatsApp would do:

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
- whether error 463 appears for a reply into a chat where the other side wrote first;
- whether a picture or a file arrives: sending one was built against the library's interface and the stand-in and never tried against WhatsApp (the upload goes to the host WhatsApp names, expected under `*.whatsapp.net`; whether WhatsApp shows the preview and takes the JPEG as made here is seen on the first real send);
- how much memory a 16 MB file needs against the 192 MB limit: it is held about three times while it is encrypted.

## The library

whatsmeow is pinned to one commit in `go.mod` (6986d8707c02, 16 Dec 2026). WhatsApp changes its protocol often and the library follows within days, so the pin has to move regularly: update it, run the tests, rebuild. The tests in `internal/wa` use the library's own types and fail if a mapping the skill relies on changes (logged out, phone gone, banned, error 463), if the library logs an info line the filter does not know, or if it no longer hands received nodes to its debug log, which is where the skill sees the code entry arrive.

The phone number tables (`github.com/nyaruka/phonenumbers`) are pinned too and age the same way: a country's new number ranges only show as "in use" after an update. They add about 4 MB to the image.

## Releasing

As for the other skills: a tag `v*` runs the tests, builds and pushes `ghcr.io/selu-bot/selu-cap-whatsapp:<version>` for `linux/amd64` and `linux/arm64`, and attaches `agent.tar.gz` to a release. The catalogue on selu.bot lists a skill once its repository was submitted there and approved; after that each release reaches it through the webhook (repository secrets `SELU_WEBHOOK_URL` and `SELU_WEBHOOK_TOKEN`).
