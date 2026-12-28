# notmuchui

A web page for sorting a big mail archive that is indexed by
[notmuch](https://notmuchmail.org/).

notmuch is a fast, tag-based mail indexer and search tool for the command line.
notmuchui puts a browser in front of it for one job: finding out what is in an
archive with years of mail, and tagging it in bulk.

- See how much mail there is, and under which tags.
- See who sends the most, limited by any notmuch search.
- Narrow a search down by clicking senders and tags and by highlighting words in
  subjects, then tag everything that matches.
- See what a change would do before it is made, and undo it afterwards.
- Keep the same choice as a rule for new mail.

It changes tags and nothing else. It is not a mail client: it does not fetch,
send or delete mail. Deleting mail by tag is up to the archive's own jobs.

**Contents:** [Requirements](#requirements) · [Quick start](#quick-start) ·
[Using it](#using-it) · [Searches](#searches) · [Rules](#rules) ·
[Options](#options) · [Several people, with login](#several-people-with-login) ·
[Security](#security) · [Limits](#limits) · [Development](#development) ·
[License](#license)

## Requirements

- notmuch 0.38 or later, built with s-expression queries. This must print `true`:

      notmuch config get built_with.sexp_queries

  See [notmuchmail.org](https://notmuchmail.org/) for how to install notmuch and
  index your mail. notmuchmore, which works like notmuch, can be used instead.
- To build it: Go 1.27.5 or later, and `make`.
- A current browser. Searching, browsing and tagging work without JavaScript.

## Quick start

    git clone https://github.com/deweysasser/notmuchui
    cd notmuchui
    make
    ./notmuchui local

It prints an address to open, on 127.0.0.1 only. The address has a token that
gives access to your mail until the program stops. Stop it with Ctrl-C.

This uses notmuch's usual configuration and **changes tags in the real index**.
To have a copy of all tags first, run `notmuch dump --output=tags.dump`;
`notmuch restore --input=tags.dump` brings them back.

If the mail is on another machine, run it there and connect with

    ssh -L 8420:127.0.0.1:8420 MACHINE

`make dist` builds a static binary in `dist/` that can be copied to any Linux
machine of the same architecture.

## Using it

**Mail**, the first page, shows all tags with their counts. A tag leads to the
people who sent that mail.

**Senders** lists addresses with their number of messages, by count, address or
domain. It remembers the last search until the browser is closed.

**Messages** is where a search is narrowed down:

- Click a sender to add the address, and once more to add the name as well.
- Click a tag to add it.
- Highlight words in a subject with the mouse to match every subject with those
  words. Hold Ctrl while you do to leave them out instead, or to copy them.
- Open a message to match others by recipient, folder, attachment and more.
- Click `and` in front of a condition to turn it into `not`, and × to delete it.

Below the messages, choose tags to add and remove. Apply them to these messages
now, to new mail as a rule, or both. The next page shows the number of messages
and a sample, and nothing changes before you confirm there. Mail that arrives or
changes after that page was shown is left alone.

**History** lists the last 100 changes. Undo reverses exactly the tags that a
change really added or removed.

## Searches

Conditions are ordinary
[notmuch search terms](https://notmuchmail.org/doc/latest/man7/notmuch-search-terms.html):

| Condition | Finds |
|---|---|
| `from:shop.example` | mail from that domain |
| `subject:"your order"` | those words, next to each other |
| `tag:inbox` | mail with a tag |
| `date:2w..` | the last two weeks |
| `date:..2w` | anything older |
| `date:2024..2025` | from 2024 to 2025 |
| `attachment:pdf` | names of attachments |
| `path:work/**` | a folder and those in it |

All conditions of a search must be met. When several are typed into one box, such
as `from:shop.example -subject:sale`, they are taken apart into one box each, and
a leading `-` or `not` moves out of the text. This is only done where it cannot
change what matches, so anything with `or` stays in one box.

A field that is repeated without an operator means "or" in notmuch: `tag:a tag:b`
finds mail with either tag. For both, write `tag:a and tag:b`, or use two boxes.

## Rules

A rule adds and removes tags on new mail that matches. Rules take effect when the
archive's index job runs them, after `notmuch new` and before it removes the tag
that marks new mail (`--new-tag`, by default `new`):

    notmuch new
    notmuch tag --batch --input=STATE/rules.batch || echo "a rule failed" >&2
    notmuch tag -new -- tag:new

The Rules page shows the file's name. **Without this line, rules are only
stored.** notmuch must be set up to give new mail that tag, as with
`new.tags=new`. notmuchui does not need to be running for rules to work.

On the Rules page:

- Rules run in order, which the arrows change.
- The search box finds rules by name, condition or tag.
- Selected rules can be turned on or off, or applied to existing mail, together. A
  summary says how many messages they match and would change.
- Rules that differ in one condition are shown as a group. **Combine** makes one
  rule of them, with "or" between what differs. It refuses if the result would not
  match the same mail that is there now, and it cannot be undone.
- A rule that does the same as another one is refused.
- A rule without a name gets one from its conditions.

Editing or deleting a rule does not change mail that is tagged already.

## Options

`notmuchui local` and `notmuchui archive` take these:

| Option | Default | |
|---|---|---|
| `--program` | `notmuch` | The program to run, `notmuch` or `notmuchmore` |
| `--notmuch-config` | as notmuch does | notmuch's configuration file |
| `--new-tag` | `new` | The tag that marks new mail until the index job is done |
| `--danger TAG=REASON` | `purge` | A tag that needs a confirmation. Can be repeated |
| `--reserved TAG` | `purge-since-*` | A tag that cannot be changed. A final `*` matches any ending. Can be repeated |
| `--state` | see below | Where rules and the undo history are kept |

Naming any `--danger` or `--reserved` tag replaces the default. `local` also has
`--port` (8420), and keeps its state in `$XDG_STATE_HOME/notmuchui` or
`~/.local/state/notmuchui`. `archive` uses systemd's `$STATE_DIRECTORY`. All
commands have `--help`.

Before the command come `--version` and the logging options. Logs go to stderr;
the address that `local` prints goes to stdout.

| Option | Environment | |
|---|---|---|
| `--log-level` | `LOG_LEVEL` | `trace`, `debug`, `info` (the default), `warn` or `error` |
| `-d`, `--debug` | | The same as `--log-level=debug`. Searches and mail are never logged |
| `-q`, `--quiet` | | The same as `--log-level=warn` |
| `--log-format` | `LOG_FORMAT` | `console`, `json`, or `auto`: `console` on a terminal, `json` otherwise |
| `--log-target` | `LOG_TARGET` | The JSON field names of a log system: `generic`, `datadog`, `ecs`, `gcp`, `loki`, `otel` or `victoria` |

### Metrics

Metrics are off unless a switch turns them on, and any number can be on at once:

| Option | Environment | |
|---|---|---|
| `--statsd[=HOST[:PORT]]` | `STATSD_ADDR` | StatsD over UDP with DogStatsD tags; bare, `localhost:8125` |
| `--prometheus[=[HOST:]PORT]` | `PROMETHEUS_LISTEN` | Serves `/metrics`; bare, on port 9464 of every interface |
| `--otlp-metrics=URL` | `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT` | OTLP over HTTP, such as `http://localhost:4318/v1/metrics` |
| `--stats-prefix` | `STATS_PREFIX` | Before every name; `notmuchui` unless set |

Each process records what it does: `web` the pages and its calls to the helpers,
`archive` its notmuch runs and changes, and `local` all but the calls, as it has no
helper.

`/metrics` has no sign-in. Bare, or with a port alone, `--prometheus` listens on every
interface, also under `local`; `--prometheus=127.0.0.1:9464` keeps it on this machine.
It shows when pages are used and changes made, but no mail, search or person.

The shipped unit for `archive` has no network (`PrivateNetwork=yes`,
`RestrictAddressFamilies=AF_UNIX`), so a helper with a metrics switch fails to start
there. To have its metrics, override both in a drop-in, as its comments say.

| Metric | Kind | Tags |
|---|---|---|
| `http.requests` | counter | `route` (the page's pattern, such as `GET /a/{archive}/senders`), `status` |
| `http.duration` | histogram, seconds | `route` |
| `http.panics` | counter | `route` |
| `rpc.calls` | counter | `op` (such as `apply`), `result`: `ok`, `stopped`, `failed` (also when the helper does not answer), or a refusal: `invalid`, `conflict` or `missing` |
| `rpc.duration` | histogram, seconds | `op` |
| `notmuch.runs` | counter | `command` (notmuch's, such as `search`), `result`: `ok`, `refused` (notmuch said no), `timeout`, `stopped` or `failed` (also when it crashed) |
| `notmuch.duration` | histogram, seconds | `command` |
| `changes` | counter | `kind` (`change` or `undo`), `status` as it ended: `done`, `undone`, `failed` or `interrupted` (counted at the next start, after a crash) |
| `changes.messages` | counter | Messages whose tags a change set |

Metrics never hold searches, addresses, tags, or who did what. Prometheus names have
`_` for `.` and counters end in `_total`, as in `notmuchui_http_requests_total`.

The state directory holds the rules, so back it up. Its history lists the IDs of
messages that were changed.

## Several people, with login

Each person has an archive of their own, with a helper that runs as the owner of
its index. The web server has no access to mail. It signs people in through OIDC
and talks to the helpers over Unix sockets.

    browser -- https proxy -- notmuchui web --+-- notmuchui archive (alice)
                                              +-- notmuchui archive (bob)

`deploy/` has a configuration and systemd units. The web server listens on
127.0.0.1:8420 unless the configuration says otherwise, and needs a proxy in front
of it for https. The proxy must pass on the `Host` header. Its access log would
hold searches, as they are part of addresses.

Set it up like this, for a person `alice` whose index belongs to the user
`alice`:

    useradd --system --shell /usr/sbin/nologin notmuchui
    install -m 755 notmuchui /usr/local/bin/
    install -m 644 deploy/*.service deploy/*.socket /etc/systemd/system/
    install -D -m 644 deploy/web.yaml /etc/notmuchui/web.yaml     # and edit it
    install -m 600 /dev/stdin /etc/notmuchui/oidc-secret          # paste the client secret
    systemctl edit notmuchui-archive@alice.service                # see the comments in the unit
    systemctl enable --now notmuchui-archive@alice.{socket,service} notmuchui-web

In `web.yaml`, each archive names the OIDC groups or subjects that may open it.
Register `PUBLIC_URL/oidc/callback` as the callback with the OIDC provider.

- The index job must be able to read `/var/lib/notmuchui/alice/rules.batch`: run
  it as the helper's user, or in its group.
- All users of an index need a common group, and `UMask=` as in the index job.
- After installing a new notmuchui, restart all of it:
  `systemctl restart 'notmuchui-archive@*.service' notmuchui-web`.
- A restart of the web server signs everyone out.

## Security

- `local` listens on 127.0.0.1 only. Anyone with the address it prints can read
  and tag your mail while it runs.
- Mail is shown as text only, without remote content or links to click, under a
  strict Content-Security-Policy.
- Text from mail or from a search box cannot reach outside its own condition.
- Logs hold the user, the operation and how it went, but never searches or mail.
- Someone who takes over the web server can read and tag the mail of every
  archive, but cannot run other commands or touch files.

## Limits

- notmuch matches whole words, not parts of them, except for sender and subject
  with a regular expression, which is slower: `subject:"/order [0-9]+/"`.
- A change works in steps of 2,000 messages. If notmuchui is stopped, what is done
  stays done, and can be undone.
- Mail hidden by `search.exclude_tags` is counted and tagged here, so numbers can
  be higher than on the command line.
- Tags that contain `"` or `\`, or start with `+`, `-` or `/`, cannot be set, as
  notmuch 0.38 mishandles them.

## Development

The project is made from the template
[golang-program](https://github.com/deweysasser/golang-program); see
[README-TEMPLATE.md](README-TEMPLATE.md). To take in later changes to the template:

    git remote add template https://github.com/deweysasser/golang-program
    git pull template main

| Command | |
|---|---|
| `make` | Build `./notmuchui` |
| `make vet` | `go vet` |
| `make test` | All tests, with the race detector |
| `make dist` | A static binary and its checksum in `dist/` |
| `make package` | A zip of the binary in `dist/`, as releases have |
| `make image` | A container image, with notmuch in it |
| `make hooks` | Install the pre-commit hooks: gofmt, vet, gosec, staticcheck, go-critic, and conventional commit messages |
| `make tools` | Install staticcheck, go-critic and gosec |

The version comes from `git describe`, through `utils/version.sh`. Commit
messages follow [Conventional Commits](https://www.conventionalcommits.org/), and
the changelog of a release is made from them.

The tests make small archives of invented mail and run against each installed
program, or against those named in `NOTMUCHUI_TEST_PROGRAMS`, separated by colons.
`make test` fails if there is none.

GitHub Actions run the checks, tests with notmuch, the build and an image on every
push, and the tests on Linux and macOS for pull requests. A `v*` tag makes a
release with binaries for Linux and macOS on amd64 and arm64, and the images
`ghcr.io/deweysasser/notmuchui` `:TAG`, `:latest` and, for a tag without `-`,
`:stable`. A tag with `-rc.` makes a draft prerelease. There is no Windows build:
notmuchui needs Unix sockets and file locks.

| Directory | |
|---|---|
| `program` | The commands |
| `internal/web` | Pages, sessions and OIDC |
| `internal/archive` | The helper that runs notmuch |
| `internal/rpc` | The connection between the two |
| `internal/mail` | Types and queries |

The design and its reasons are in `docs/superpowers/specs/`.

## License

[MIT + No Capture 1.1](https://github.com/the-shop/mitnc/tree/v1.1)
(`LicenseRef-MITNC-1.1`), copyright 2026 Dewey Sasser. It gives the rights of the
MIT license, commercial use included, to everyone except the AI companies that its
section 2 excludes. It is source-available, not an OSI open source license. The
text in [LICENSE](LICENSE) is what counts.
