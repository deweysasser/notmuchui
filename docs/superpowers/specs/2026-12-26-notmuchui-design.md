# notmuchui: design

Status: approved 2026-12-26. Decisions marked **[user]** were made by the
user; everything else is the author's call and can be changed.

## Intent

A web page for sorting a large mail archive: see what is in it, find who sends
the most, look at a sender's mail, pick out what a group of messages has in
common, and tag them all. The same choice can be kept as a rule for mail that
arrives later. **[user]**

It works with both `notmuch` (0.38 or later) and `notmuchmore`. **[user]**

## Goals

1. Start page: message counts and the tags in use, with counts. **[user]**
2. Senders and their message counts, limited by a search the user types. **[user]**
3. From a sender to that sender's messages. **[user]**
4. Select part of a subject line, or another trait, and tag what matches. **[user]**
5. Lasting rules. **[user]**
6. Login through OIDC. **[user]**
7. An archive per person, kept apart from the others. **[user]**

## Non-goals

- Reading mail as a daily client; writing or sending mail.
- Deleting mail. The UI only changes tags. (A site may delete mail by tag.)
- Views of one archive limited per user.
- Fetching or indexing mail; attachments; HTML rendering of messages.

## Anti-goals: failures even if everything else works

- Tagging messages the user was not shown in the count.
- One person seeing another's mail.
- A bad rule stopping the site's index job.

## Approaches considered

| | Trade-off |
|---|---|
| 1. One service that runs notmuch directly | Fewest parts, but one account that can read and write everyone's mail |
| **2. Web server plus a helper per archive (chosen [user])** | More to deploy; file access and parsing of hostile mail stay within one archive |
| 3. One service with its own database of senders and subjects | Matches fragments of subjects, but a second store of private data that goes stale |

Limit of 2: helpers trust the web server to say which archive is meant. Someone
who controls the web server can use the helpers' operations on every archive.

## Parts

One Go binary, `notmuchui`:

- **`notmuchui web`**: OIDC, sessions, pages. Has no access to mail files or
  indexes. Listens on loopback; TLS is the site's reverse proxy.
- **`notmuchui archive`**: one per archive, running as the Unix user that owns
  the archive's index. JSON over HTTP on a Unix socket that only its own user
  and the web server's user can open. Runs the configured notmuch program as a
  child process, without a shell, with arguments as separate values.

Web configuration: listen address, public URL, OIDC issuer, client ID, secret
file, and a list of archives (name, socket, allowed OIDC groups and subjects).
Helper configuration: name, socket, notmuch program, `NOTMUCH_CONFIG`, state
directory, tags needing confirmation, reserved tags.

A login with one archive goes straight to it, with several gets a choice, and
with none gets a 403 page. Access is checked on every request, not only at login.

### Helper operations

Nothing else is reachable; there is no "run this command".

| Operation | notmuch command |
|---|---|
| summary | `count`, `search --output=tags`, `count --batch` for the tag counts |
| senders | `address --output=sender --output=count --deduplicate=address --format=json` |
| messages | `search --output=messages --sort=newest-first --limit --offset`, then `show --body=false` for those IDs, as `show` alone pages by thread |
| message | `show --format=json` for one ID |
| preview | `count --lastmod` and the first messages |
| tag, undo | `tag`, `tag --batch` |
| rules | list, save, enable, disable, reorder, delete |

Every query is bounded in time and output size, and is stopped when the browser
goes away. Changes are not stopped that way: they run as jobs whose progress the
page shows, one at a time per archive. They may wait for the index lock while
the site's index job runs, and the page says so.

A change fixes the IDs of its messages once, and then works in steps of 2,000:
find which of these lack the tag, store that in the change's journal, tag them.
So others get at the index in between, and when the helper is stopped it ends
the step under way (or gives up after 15 seconds) and marks the change as
interrupted. Undo reverses the journal, whatever was reached.

On 199k messages the senders query over everything takes about 1 s and other
queries well under that, so nothing is cached.

## Pages

**Start.** Total and unread messages; a table of tags
with counts; a search box. A tag opens the senders page for `tag:X`.

**Senders.** A search box with ordinary notmuch syntax; below it address, name
and count, most first. The list can be filtered by name and sorted.
The search is in the URL, so it can be bookmarked. A sender opens Messages.

**Messages.** The combined query (search and `from:"address"`), and per message
the date, sender, subject and tags, 50 a page, newest first. A click shows the
text of the message. Everything counts messages, not threads.

**Picking criteria**, on the Messages page. Selecting words in a subject adds
`subject:"those words"`. Other traits are offered as buttons for a message:
sender, sender's domain, recipient, folder, attachment name, each tag, and the
extra headers the archive's `index.header.*` settings make searchable. Each can
be added or excluded, and the resulting query stays visible and editable.
notmuch matches whole words, so a selection grows to whole words. Words over 64
bytes are not indexed; for those a regular expression is used.

Such text was written by whoever sent the mail, and quoting does not contain it:
notmuch 0.38 also ends quotes at curly ones, and reads `subject:"(date:1970..)"`
as a query of its own. So only letters, digits and single signs between them are
kept, and anything else becomes a space or an escaped regular expression. Tests
check this with random hostile values in both programs.

A sender's address matches by its words, so `bob@example.net` also finds
`jim-bob@example.net`. The pages list the senders found when there are several.

**Tagging.** With a query in place: tags to add, tags to remove, the count, a
sample of the matches, and two boxes: "tag these now" and "also apply to new
mail".

**Rules.** Each rule's name, query, tags, creator, date, state, and how many
messages it matches today. Edit, disable, reorder, delete, and run on existing
mail, which goes through the same preview.

**History.** Changes made here, by whom, with undo.

## Behaviour that must be right

**Hidden mail is counted.** `count` leaves out mail with `search.exclude_tags`,
but `tag` changes it. Everything here uses `--exclude=false`, so numbers can be
higher than on the command line, and what is shown is what is tagged.

**Combining queries.** User text is never pasted into a larger query. Joining
`tag:new and (` + text + `)` lets a stray `) or (` widen the match, which was
seen with notmuch 0.38.3. Combinations use s-expressions with the text inside
`(infix "…")`, which both programs keep contained. The helper refuses to start
if the program lacks `built_with.sexp_queries`. `*` becomes `()`, as `(infix "*")`
matches nothing in notmuch. A query is a list of terms, each included or
excluded, and each term is one `infix`.

**Several tags at once.** With `--query=sexp`, `notmuch tag +a -b` in 0.38.3
skips messages that do not need both changes, and says nothing. So rules put the
s-expression inside an ordinary query, `sexp:"…"`, and a change made here names
its messages and has one tag per line.

**Tag what was previewed.** The preview returns the database's UUID and
revision. Applying adds `(lastmod * REVISION)`, so mail that arrived or changed
since is left out. If fewer match than were shown, the page says how many and
why. If the UUID changed, the preview must be repeated.

**An empty query is refused** for tagging; `*` must be typed.

**Tags with `"` or `\`, or that start with `/`, are refused**, as notmuch 0.38.3 writes a broken query
for them.

**File names.** With `maildir.synchronize_flags`, notmuch renames files when
flags such as `unread` change. That is left to notmuch, so the helper's user
must then be able to write the mail.

**Undo.** Before a change, the helper stores for each tag the IDs of the
messages it will really change. Undo reverses just those. The last 100 changes
are kept.

**Dangerous tags.** Adding a tag from the site's list (such as one that leads
to deletion) needs a second confirmation that states the tag's configured
description and the number of messages. This covers rules, and undo when it puts
such a tag back. Reserved tags,
which the site's own jobs use, can be neither added nor removed.

## Rules

A rule is a name, a query, tags to add and remove, and whether it is on. The
helper keeps the rules in its state directory and writes the active ones, in
order, to a file for `notmuch tag --batch`:

    +receipts -inbox -- sexp:"(and (tag new) (and (infix ""from:news@shop.example"")))"

The site's index job runs that file on newly indexed mail, after its own rules
and before it removes the `new` tag. So rules work when the UI is not running,
and any rules the site keeps elsewhere are untouched. The tag marking new mail
is configurable.

- The file is replaced atomically.
- notmuch stops at the first broken line and notmuchmore goes on, so every rule is checked by running
  it as a `count` before it is saved, and the whole file is checked again when
  the notmuch program changes. If the archive does not answer, the old file stays.
- The index job must treat a failure of this file as a warning, not stop.
- Rules act on new mail only. Editing or deleting one changes no existing tags.

## Security

- OIDC code flow with PKCE; `state` and `nonce` checked. Users are identified by
  issuer and `sub`; groups are taken at login; sessions last 12 hours,
  at most 20 for a user, and only for users with an archive.
- `__Host-` cookie, `Secure`, `HttpOnly`, `SameSite=Lax`; cross-origin writes
  refused; no change happens on a GET.
- Mail content is hostile: escaped by `html/template`, shown as text only,
  strict Content-Security-Policy, no remote content, links not clickable. A
  message with only HTML is shown as text extracted from it.
- Logs hold user, archive, operation and count. No subjects, addresses,
  queries or tokens. notmuch's error text can hold the query, so it goes to the
  user but not to the log.
- Helpers accept only values that fit the operation, and cap request sizes.

## Trying it without a login

`notmuchui local` runs both parts in one process for the current user, on
loopback only, and prints an address with a random token
that is valid until it stops. It is for trying the
program over an SSH tunnel.

## Technology

Go, Kong, zerolog, go-oidc, `html/template`, and a small amount of plain
JavaScript embedded in the binary. No JavaScript build. Searching, browsing and
tagging work without JavaScript; selecting words in a subject needs it.

## Testing

- Helper tests run against both real programs on generated mail, including
  queries with stray brackets and quotes, odd IDs, and hostile headers.
- Properties: tagging changes exactly the previewed set while other writers
  run; undo restores the dump exactly when nothing else changed.
- Web tests with a fake OIDC provider: every route refuses a user without
  access to that archive.
- No real mail in the repository or its tests.

## Deployment

Example systemd units and a configuration are part of this repository. The
site's own changes (services, OIDC client, the line in the index job, and
backup of the helper's state directory) belong to the site's configuration, and
are proposed separately.

## Left to the builder

Package layout, wire format between the parts, look of the pages, and the time
and size limits.
