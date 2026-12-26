# notmuchui

A web page for sorting a big mail archive that is indexed by
[notmuch](https://notmuchmail.org) 0.38 or later, or by notmuchmore.

- See how much mail there is, and under which tags.
- See who sends the most, limited by any notmuch search.
- Open a sender's messages, select words in a subject, and tag everything that
  matches. A preview comes first, and changes can be undone.
- Keep the same choice as a rule for new mail.

It changes tags and nothing else. Deleting mail by tag is up to the archive's
own jobs.

## Try it

    make
    ./notmuchui local                          # uses notmuch and its usual configuration
    ./notmuchui local --program notmuchmore

It prints an address to open, on 127.0.0.1 only. If the mail is on another
machine, run it there and connect with `ssh -L 8420:127.0.0.1:8420 MACHINE`.
Tags are changed in the real index. Rules and the undo history are in
`~/.local/state/notmuchui`.

## Rules

Rules take effect when the archive's index job runs them, after `notmuch new`
and before it removes the tag that marks new mail (`--new-tag`, by default
`new`):

    notmuch tag --batch --input=STATE/rules.batch || echo "a rule failed" >&2

The Rules page shows the file's name. Without this line, rules are only stored.
notmuch must be set up to give new mail that tag, as with `new.tags=new`.

## Tags that need care

Adding `purge` needs a confirmation, and `purge-since-*` and the tag for new mail
cannot be changed. Set your own with `--danger TAG=REASON` and `--reserved TAG`;
these replace the defaults.

## Several people, with login

Each person has an archive of their own, with a helper that runs as the owner of
its index. The web server has no access to mail. It signs people in through OIDC
and talks to the helpers over Unix sockets.

    browser -- https proxy -- notmuchui web --+-- notmuchui archive (alice)
                                              +-- notmuchui archive (bob)

`deploy/` has a configuration and systemd units. The proxy must pass on the
`Host` header. Its access log would hold searches, as they are part of addresses.

Set it up like this, for a person `alice` whose index belongs to the user
`alice`:

    useradd --system --shell /usr/sbin/nologin notmuchui
    install -m 755 notmuchui /usr/local/bin/
    install -m 644 deploy/*.service deploy/*.socket /etc/systemd/system/
    install -D -m 644 deploy/web.yaml /etc/notmuchui/web.yaml     # and edit it
    install -m 600 /dev/stdin /etc/notmuchui/oidc-secret          # paste the client secret
    systemctl edit notmuchui-archive@alice.service                # see the comments in the unit
    systemctl enable --now notmuchui-archive@alice.{socket,service} notmuchui-web

- The index job must be able to read `/var/lib/notmuchui/alice/rules.batch`: run
  it as the helper's user, or in its group.
- All users of an index need a common group, and `UMask=` as in the index job.
- After installing a new notmuchui, restart all of it:
  `systemctl restart 'notmuchui-archive@*.service' notmuchui-web`.
- Back up each helper's state directory: it holds the rules.
- Someone who takes over the web server can read and tag the mail of every
  archive, but cannot run other commands or touch files.
- A restart of the web server signs everyone out.

## Limits

- notmuch matches whole words, not parts of them, except for sender and subject
  with a regular expression, which is slower.
- A change works in steps of 2,000 messages. If notmuchui is stopped, what is done
  stays done, and can be undone.
- Mail hidden by `search.exclude_tags` is counted and tagged here.
- Tags that contain `"` or `\`, or start with `+`, `-` or `/`, cannot be set, as
  notmuch 0.38 mishandles them.

The design and its reasons are in `docs/superpowers/specs/`.
