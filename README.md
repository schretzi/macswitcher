---
created: 2026-09-07
type: unsorted
---

# macswitcher

`macswitcher` switches macOS network contexts and keeps DNS, Unbound, proxy,
Alpaca, Kerberos, and application lifecycle settings together for each location.

## Build

```sh
go build -o macswitcher ./cmd/macswitcher
```

Requires macOS, Go 1.27.5 (pinned in `go.mod`; `GOTOOLCHAIN=auto` fetches it),
`alpaca`, and optionally Docker Desktop and Unbound.

## Install

```sh
brew install schretzi/tap/macswitcher
```

(published to [schretzi/homebrew-tap](https://github.com/schretzi/homebrew-tap)
by the release pipeline; see [Releasing](#releasing) below)

## Configuration

Installation is managed by the MacbookSetup Ansible repository. The CLI reads
the linked global file and context files from:

```text
~/.config/macswitcher/config.yaml
~/.config/macswitcher/contexts/home.yaml
~/.config/macswitcher/contexts/remote.yaml
~/.config/macswitcher/contexts/work.yaml
```

`config.yaml` contains app-global settings such as the local proxy,
network-service defaults, application lifecycle commands (including Docker),
and the shared Alpaca binary and command. Context files contain only
location-specific overrides and references to those named daemons. The
private and work overlays supply their own context files; the public repository
contains only generic defaults and an empty work starter.

```yaml
mac_network_location: Automatic
dns:
  network_services: []
  resolvers:
    - 127.0.0.2
  # Optional. The name a switch resolves to decide whether DNS came up.
  check_host: intranet-host.example.com
  # Optional. DNS search list, completing single-label names.
  search_domains:
    - corp.example.com
  # Optional. Hands DNS back to DHCP before anything else, on every switch
  # into this context, and uses whatever DNS servers DHCP then offers as this
  # switch's upstream forwarders instead of this context's own `upstreams:`.
  reset_to_dhcp: true
proxy_mode: direct
apps:
  reload:
    - unbound
```

`dns.check_host` overrides the name a switch resolves to prove DNS is working
before it goes any further. The defaults are the forward proxy's own hostname
in `forward` mode and `google.com` otherwise, and both assume the network
resolves public names — which a corporate network reached over a VPN need not
do. Where its resolvers serve the intranet only, `google.com` tests something
the network was never going to answer, and a switch that in fact worked is
reported as failed. Point `check_host` at an intranet name that is always
resolvable on the network the context describes. An explicit value wins over
the forward proxy's hostname.

`dns.search_domains` sets the DNS search list, which completes single-label
names. A corporate PAC may nominate its proxy by short name — `PROXY
proxy:8080` — and nothing but the search list can turn that into a resolvable
address. Without it every request through that proxy fails, and because the
failure is reported by the local proxy rather than by DNS it arrives as a
`502 Bad Gateway`, naming the wrong culprit entirely.

The list is applied on every switch, including when a context names none: in
that case it is *cleared*. This is deliberate. A search domain that outlived
the context needing it goes on completing short names against a network the
machine has since left, which resolves them to nothing or, worse, to something
unintended on the current network.

`dns.reset_to_dhcp` and `dns.upstream_source` are two settings, and keeping
them apart is the point.

`reset_to_dhcp` fixes a specific repeat failure: a resolver address left over
from the PREVIOUS context — typically a local resolver's loopback alias, which
only means anything on the network that context describes — survives a location
change and breaks DNS before this context ever gets a chance to apply its own.
Set it on a context describing a network you arrive at from elsewhere (the
classic case is an office context reached after leaving home). It clears every
network service's DNS servers back to DHCP before anything else happens, and
nothing more.

`upstream_source` says where *this switch's* upstream forwarders come from:

| value | forwarders |
| --- | --- |
| `fixed` (default) | the context's own `upstreams:` list |
| `dhcp` | whatever DNS servers the live lease offers, read back from it |

With `dhcp` the detected servers replace `upstreams:` in memory for that one
switch — the context file is never rewritten — so a renumbered DHCP-supplied
resolver is picked up automatically. Use it only on a context whose network
DHCP genuinely describes, such as an office LAN that hands out the corporate
resolvers.

The two used to be one flag, and the conflation was expensive. Setting
`reset_to_dhcp` also replaced the context's declared upstreams with whatever
the local router offered — so a VPN context that wanted the reset (because a
stale resolver stops the tunnel resolving its own gateway) silently lost the
corporate resolvers it had declared and forwarded `.` to the home router
instead. On one real machine four of five contexts that set both were affected,
and nothing reported it: public names still resolved, and only the parts of the
intranet not covered by a per-domain `forward-zone` were gone. The default is
now `fixed`, because a context that bothered to declare `upstreams:` meant
them.

Both are properties of the context rather than of the `switch` command, so they
apply the same way whether the switch starts from the CLI or from the TUI's
switch modal, which simply runs `macswitcher switch <context>` under the hood.

The global and context configuration files use YAML. Runtime context selection
is kept separately in `state.json`; Docker's own `~/.docker/config.json` also
remains JSON. The global file holds the shared local-proxy, Alpaca, DNS and
Unbound settings plus the `daemons:` registry. Context files hold the active
mode, optional `forwarder_proxy` settings, and the four `apps:` action lists.

### `daemons:` — one registry

Everything macswitcher can show the state of, act on, or let a context act on
lives under `daemons:`, keyed by a name you choose.

There used to be two blocks. `daemons:` held launchd labels for the TUI to
display; `applications:` held command lists for a switch to run. Anything that
wanted both had to appear in both — so an entry would name a label in one place
and then hand-write `launchctl bootstrap` against that same label in the other,
spelling it out several more times inside shell strings. The split was never
between kinds of thing, only between two things macswitcher wanted to do with
the same thing.

The one real distinction is whether launchd knows the entry:

| | with `label:` | without `label:` |
| --- | --- | --- |
| what it is | a launchd job | a plain program (Docker Desktop) |
| state in the TUI | loaded/running/pid/runs, from `launchctl print` | none, beyond `status_command` |
| how actions run | `launchctl`, derived from `label`+`scope`+`control` | its own `start`/`stop`/`restart`/`reload` |
| commands needed | none | they are the only way to act on it |
| `enable`/`disable` | yes | no — there is no launchd override to set |

```yaml
daemons:
  unbound:                        # label and scope are the whole entry
    label: sh.brew.unbound
    scope: system

  vpn:
    label: com.example.vpn
    interface: utun99             # makes it a tunnel - see below

  ollama:
    label: com.example.ollama
    control: process              # RunAtLoad=false - see below
    status_command: ollama ps 2>/dev/null || echo "stopped"

  docker:                         # no label: a GUI app, not a launchd job
    start: [open, -a, Docker]
    stop: [osascript, -e, 'tell application "Docker" to quit']
    running_command: pgrep -x 'Docker Desktop' >/dev/null
    status_command: docker ps -q | wc -l
```

`running_command` is what gives a label-less entry a state at all: it runs on
every refresh and exit 0 means running. It does second duty as the arbiter of
whether a start or a stop worked: when the command exits non-zero, macswitcher
asks the probe before reporting a failure, because an exit code answers "did
the command return cleanly" and the question is "is the thing in the state I
asked for". `osascript -e 'tell application "X" to quit'` routinely exits
non-zero because the application dies before it can reply — the app is gone,
the stop worked, and without the probe that was reported as a failure. Without one such a row can only report
what it is able to *do*, which is not what a status list is for.

Keep it cheap — it runs every five seconds — and **verify the process name
against `pgrep -l` rather than guessing it from the application**. They differ
exactly where it matters: `open -a Docker` opens Docker.app, whose process is
`Docker Desktop`, so `pgrep -x Docker` matches nothing and reports a running
engine as stopped. `status_command` then answers the follow-up question —
how many containers — as the row's detail.

An entry with neither a label nor any command is **hidden** from the TUI
rather than shown as "not configured": until you fill it in, its absence is the
honest report.

`control:` selects which of launchd's two levels an action acts on. The default
`job` is bootstrap/bootout, which loads and unloads the job definition — right
for the usual `RunAtLoad` job, where loading it is starting it. `process` is
kickstart/kill, which acts on the process of a job that stays loaded, and is
**required** for a `RunAtLoad=false` job: bootstrap would only register it and
run nothing, which looks like success and leaves the server down. Restart is
`kickstart -k` under both, falling back to a start when the job is not loaded.

Action fields are **argv lists**, executed without a shell. A command that
needs a shell asks for one — `[sh, -c, "a && b"]` — which makes the cost
visible where it is paid, and keeps a command matchable by a sudoers rule. They
are an override for an entry that has a label, and mandatory for one that does
not. `reload` on a labelled entry is `kill -HUP`, since launchd has no reload
of its own. An entry with `stop` and `start` but no `restart` is restarted as
the two in order.

### `apps:` — what a context does to them

A context's `apps:` lists name `daemons:` entries, and run in **two phases at
opposite ends of the switch**:

- **`stop` runs first**, before the DHCP reset, before preflight, before
  anything asks the network a question. The case that forces it: switching into
  an office context while the VPN from the previous one is still up. The tunnel
  owns the default route and its own resolvers, so the DHCP reset gets no lease
  and preflight resolves nothing — the switch dies at step one having
  established only that the machine is still on the network it is trying to
  leave.
- **`restart`, `reload` and `start` run after** the network location has been
  selected, because a tunnel has to dial out over the network the machine is
  now on, and an agent restarted before the move comes back holding the old
  network's idea of everything.

`macswitcher config validate` fails if a context names something that is not
under `daemons:`, or something that has no way to perform the verb asked of
it — and the `C` editor in the TUI only offers the entries that can.

### `network:` — the machine's own IP configuration

A context can set each network service to DHCP or to a static address:

```yaml
# contexts/lab.yaml
network:
  Wi-Fi:
    ipv4: dhcp
  Targus USB-C DV4K Docking Stati:
    ipv4: manual
    address: 10.0.0.50
    netmask: 255.255.255.0     # or: 24
    router: 10.0.0.1
```

For a network with no DHCP server at all, or one where this machine needs a
fixed address — and per service, so the same context can describe the cable
and the Wi-Fi differently depending on which is actually there.

Three properties worth knowing, each of which is a deliberate choice:

**A service not named here is left exactly as it is** — not set to DHCP.
"Unmentioned" has to mean "none of my business", or a context that configures
the Wi-Fi would silently take the dock's static address with it, and every
`network:` block would become a declaration about hardware its author may never
have seen.

**A service the machine does not have right now is skipped with a note**,
not an error. A context describing a dock is perfectly valid on a day the dock
is unplugged; that is the whole reason this is keyed per service.

**Service names are matched case-insensitively.** Partly because nobody should
have to get the capitalisation of `Targus USB-C DV4K Docking Stati` right by
hand, and partly because the config loader lower-cases every map key anyway, so
`Wi-Fi` arrives as `wi-fi` whatever the file says.

This runs as the **first** step of a switch after the stops, before the DNS
reset and before preflight — everything after it needs an address: the DHCP
reset has no lease to read without one, preflight has nothing to resolve with,
and a tunnel cannot reach its own gateway.

It is also the only step that verifies its own result. `config validate` checks
each block on its own terms (parseable addresses, and an address and router
that are actually in the same subnet — the commonest way to write a static
configuration that cannot possibly work); the switch then reads the address
back and **fails before touching DNS or the proxy** if it did not take. Getting
this wrong should cost you an address, not an address plus a resolver plus a
proxy on a machine that can no longer be asked what happened. A DHCP service is
the exception: which address the server hands out is its business, and an
unplugged service must not fail a switch that only asked for DHCP, so that case
warns and continues.

IPv6 is deliberately absent. `-setv6manual` is its own topic and a
misconfigured IPv6 is considerably harder to diagnose than a misconfigured
IPv4; it can be added when there is a case that needs it.

In the TUI's `C` editor each service gets one field, written compactly:

```
(empty)                                leave this service alone
dhcp                                   hand it back to DHCP
10.0.0.50/24 via 10.0.0.1              static
10.0.0.50/255.255.255.0 via 10.0.0.1   the same thing
```

### Tunnels: `interface:`

Setting `interface:` on an entry makes it a tunnel, and that is behaviour
rather than documentation. A context that starts it waits for the interface to
carry an address before going on; a context that stops it waits for the
interface to go away before the DHCP reset runs; and the resolver rewrite is
held back until the tunnel exists, because the tunnel has to resolve its own
gateway through the network the machine is still on.

This used to be keyed on an entry literally being named `vpn`. The name was a
convention nothing enforced, so a second tunnel under any other name silently
got none of it, and the one thing that actually mattered — that an interface
has to come up — was stated nowhere a reader or a validator could check.

### The launchd environment

Setting the proxy also publishes it into the user's launchd GUI domain with
`launchctl setenv`, alongside the system, shell and Docker settings.

This exists because launchd does not source the shell's rc files. A LaunchAgent
starts with an environment holding little more than `PATH`, so the
`~/.zsh/rcs/proxy` file every interactive shell reads is invisible to it — an
agent that works perfectly when you run it by hand fails as a background job,
which is a confusing way to find out.

It is worth knowing what that failure looks like. A Go program whose transport
has no proxy resolves the target host itself; with a proxy it never resolves
the name at all and hands it to the proxy instead. So a missing proxy surfaces
as `lookup oauth2.googleapis.com: no such host` — a DNS error for a problem
that has nothing to do with DNS.

`launchctl setenv` only reaches processes started *after* it runs, and Go
caches the environment on its first `http.ProxyFromEnvironment` call, so a
running agent cannot pick up a change either way. Agents that consume the proxy
therefore have to be restarted, and are named in `local_proxy.restart_agents`:

```yaml
local_proxy:
  host: 127.0.0.1
  port: 3128
  restart_agents:
    - tunneling
```

Each entry names a `daemons:` key and is restarted after the proxy is
applied. That is deliberately not a context's `apps.restart` list: those run
early in a switch, before DNS and long before the proxy, so an agent restarted
there would inherit the environment of the context being left. Nor does the
list vary by context — an agent that consumes the proxy needs the restart in
every context, including the one that turns the proxy off.

### Bypassing the proxy

There are four independent places a host can be excluded from the proxy, and
they do not use the same syntax or apply in the same modes. Getting one of them
right is usually not enough.

| layer | reaches | applies in |
| --- | --- | --- |
| `NO_PROXY` (shell, Docker, launchd) | CLI tools and anything using Go/curl conventions | every mode |
| macOS bypass list | GUI applications and browsers | every mode |
| `filter_proxy.direct` | traffic through the filtering proxy | **`direct` mode only** |
| the upstream PAC | traffic alpaca forwards | `forward` mode |

Both `NO_PROXY` and the macOS bypass list are generated from a single
`local_proxy.no_proxy` list, because keeping two hand-maintained lists in step
is a losing game.

The one that catches people out is `filter_proxy.direct`. The generated filter
PAC is only in the path in `direct` mode (`filterProxyAppliesTo`) — in
`forward` mode alpaca reads the *corporate* PAC instead, so an entry added
there has no effect under VPN. It is the right place for hosts that must skip
TLS inspection, and the wrong place for hosts that must skip the proxy.

That is why the macOS bypass list is managed here rather than left to the
upstream PAC: it works in every mode, needs no cooperation from a PAC file
nobody controls, and preserves alpaca's automatic PAC refresh.

Note the two syntaxes differ in a way that fails quietly. Go matches
`no_proxy` entries against domain *labels*, so `intra` covers `intra` and
`*.intra` — but not `gtt.apps.main.intra.example.net`, which needs its own
`.intra.example.net` entry. `networksetup` matches literally unless there is a
`*`, so each name is written out in both forms.

`proxy_mode` accepts exactly three values:

- `off` — removes all proxy configuration (system network services, the macOS
  bypass list, the `~/.zsh/rcs/proxy` shell env file, Docker's
  `~/.docker/config.json`, and the launchd environment) and stops the local
  proxy service.
- `direct` (default) — points system settings at the local proxy, and the
  local proxy reaches the internet directly. Any `forwarder_proxy` block is
  ignored in this mode.
- `forward` — points system settings at the local proxy, and the local proxy
  forwards requests to the upstream proxy defined in the required
  `forwarder_proxy` block. `macswitcher config validate` fails if
  `proxy_mode: forward` is set without a `forwarder_proxy` block.

A forward context must additionally tell alpaca *where* the upstream is, and
`forwarder_proxy.proxy_server` alone does not: alpaca has no "always use this
upstream" flag, and learns one only from a PAC file (`-C`) or from
`{{upstream_proxy}}` in `alpaca.command`. A context with
`proxy_mode: forward`, a fully populated `forwarder_proxy` and no
`pac_file` therefore used to start alpaca with nothing but its listen address —
whereupon it connected **directly**, while the system network services, the
shell, Docker and launchd all pointed at it and `PROXY_STATE` read `on`.
Traffic left the machine outside the proxy and nothing reported a problem.

`macswitcher config validate` now fails on that combination, and
`macswitcher proxy run` refuses to start rather than connect directly — the
failure is invisible from every other angle, so the proxy itself has to be what
declines.

Forwarder credentials are either read from the macOS Keychain (NTLM/Basic) or
taken from a Kerberos ticket file — see below.

A `forwarder_proxy` block belongs to a context file, for example
`~/.config/macswitcher/contexts/work.yaml`. `proxy_server` and `port` are
always required and identify the upstream proxy macswitcher forwards to; the
rest of the block depends on how that proxy authenticates.

**NTLM/Basic (Keychain-backed password)**:

```yaml
proxy_mode: forward
forwarder_proxy:
  proxy_server: proxy.example.com
  port: 8080
  username: jdoe
  password_keychain_service: macswitcher-work-proxy
  password_keychain_account: jdoe
  pac_file: https://proxy.example.com/proxy.pac
  auth_allowlist:
    - proxy.example.com
```

- `username` and `password_keychain_service` are required; the password itself
  is never stored in the config and is read from Keychain at runtime (see
  `proxy password-set` below). `password_keychain_account` is optional and
  defaults to `username` when omitted.
- `pac_file` is optional and, if set, points to the PAC URL to configure for
  this context.
- `auth_allowlist` is optional but strongly recommended: it restricts which
  proxy hosts may receive the stored credentials, even if a PAC file selects a
  different host. Leaving it empty, or using `*`, is permissive and triggers a
  `config validate` warning.

**Kerberos/Negotiate**: configure the ticket location once in
KerberosKeepAlive.

alpaca authenticates to the forward proxy by trying Negotiate, then NTLM, then
Basic, and drops any method it has no credentials for. macOS GSS uses its
default credential cache, while KerberosKeepAlive deliberately refreshes the
`ccache_path` named in its own profile. In forward contexts macswitcher passes
that path as `KRB5CCNAME=FILE:<ccache_path>` to alpaca, so its Negotiate token
uses the ticket KKA actually maintains. Keep the ticket alive with
KerberosKeepAlive and it is used automatically.

macswitcher's part is the last rung: it reads the `forwarder_proxy` password
from the Keychain and passes it to alpaca as `BASIC_CREDENTIALS`. Without it a
context whose ticket has expired — or whose KDC cannot be discovered — has no
usable authentication method at all, and every request through the proxy
fails. Basic is slower, authenticating per request, and weaker, which is why
it is last and not first.

The password is passed through the environment and never on the command line.
The command line is echoed into the startup banner, which is written to
`~/Library/Logs/macswitcher.log` and collected from there into every
diagnostic snapshot — a bundle made to be attached to a message. That is the
real exposure; `ps` is a lesser one, since macOS shows another user's argv only
to root.

There is accordingly no `{{password}}` or `{{upstream_url}}` template token.
Both existed to put a credential into argv, and no pattern-based redaction
covers every shape an operator might write — `--password=x` and `-p x` both
slipped past the one that was there. `alpaca.command` carries
`{{upstream_proxy}}` for the upstream's `host:port` and nothing secret.

There is no `ticket_file` setting. It used to exist and conflated two separate
questions — where the ticket lives, and whether the proxy authenticates with
it. the TUI and alpaca's `KRB5CCNAME` both read the location from
KerberosKeepAlive's own `ccache_path`, which is the thing that creates the
file.

cntlm is likewise gone, along with the `{{cntlm_conf}}` template token. alpaca
speaks NTLM directly; there is nothing left for a bridge to do.

The public config contains no environment-specific IPs, hostnames, usernames,
PAC URLs, or proxy credentials. Put those values in the private/work overlays.
Secrets (Keychain passwords and Kerberos ticket files) are never configuration
file values.

For a machine not managed by Ansible, `macswitcher config init` creates a
`home` context from the current macOS network location, network services, DNS
resolver, and the default upstreams already in unbound's `forwarders_file`,
plus an intentionally empty `work` context.

### DNS: unbound

macswitcher resolves local DNS through unbound only. A context switch rewrites
unbound's forwarders file with the context's `upstreams` and restarts
unbound — nothing else is touched:

```yaml
dns:
  local_resolver: 127.0.0.2   # unbound's loopback alias
unbound:
  forwarders_file: /opt/homebrew/etc/unbound/conf.d/forwarders.conf
```

Unbound's forwarders are managed at `unbound.forwarders_file`, e.g.
`/opt/homebrew/etc/unbound/conf.d/forwarders.conf`. Ansible initially links
this path to its default `Dotfiles/unbound/forwarders.conf`. Before writing
context-specific forwarders, macswitcher removes only that symlink and creates
a real runtime-managed file, so the repository source is never modified.
Leave `unbound.forwarders_file` empty and macswitcher never touches it.

Store forwarder proxy credentials in Keychain:

```sh
./macswitcher proxy password-set
```

Validate all global and context files with `./macswitcher config validate`.

## Commands

```sh
./macswitcher switch home
./macswitcher switch remote
./macswitcher switch work
./macswitcher preflight work
./macswitcher snapshot --reason 'switch to office left DNS broken'
./macswitcher status
./macswitcher proxy set
./macswitcher proxy unset
./macswitcher proxy detect-auth --proxy '<proxy-host>:<port>'
./macswitcher service install
./macswitcher service start
./macswitcher service restart
./macswitcher service status
./macswitcher the TUI
```

Legacy aggregate configuration files are read for migration; the next write
stores contexts under `contexts/`.

### What `switch` actually does

`macswitcher switch <context>` runs, in order:

0. **Stop what this context wants down** — the context's `apps.stop` list,
   waiting for any tunnel among them to actually release its interface. First,
   because a VPN still holding the default route is what stops the DHCP reset
   from getting a lease and preflight from resolving anything.
1. **Configure the network services' IP addresses** from the context's
   `network:` block, and verify each static address took — see
   [`network:`](#network--the-machines-own-ip-configuration). Everything below
   needs an address.
2. **Reset DNS to DHCP**, if the context asks for it (`dns.reset_to_dhcp`), and
   resolve where this switch's upstreams come from (`dns.upstream_source`).
3. **Preflight** — resolve the names the switch depends on, before anything
   further is changed. See [Preflight](#preflight) below.
4. Persist the selected context as current (survives even if later steps warn/fail).
5. `scselect` the context's macOS network location, if set (warns, doesn't abort, on failure).
6. Start, restart and reload the context's remaining daemons, while the machine
   can still resolve names through the network it is currently on. A tunnel
   here is waited for until its interface carries an address.
7. Rewrite unbound's forwarders file from the context's `upstreams`, if any,
   and restart unbound via `daemons.unbound` (warns if that's
   not configured — a stale forwarders load is a common source of "it takes
   forever after switching" symptoms).
8. Point the network services' DNS servers at `dns.local_resolver` (or the
   context's `dns.resolvers` override).
9. Flush the system DNS cache (`dscacheutil -flushcache` +
   `killall -HUP mDNSResponder`, both via `sudo -n` — see below).
10. **Verify DNS actually works** before touching the proxy: resolve
   `google.com` for `off`/`direct` modes, or the forward proxy's own
   `proxy_server` hostname for `forward` mode. If this fails, `switch` stops
   here with an error and a hint to fix DNS and rerun — none of the
   remaining steps (proxy service, app sync) can work with broken DNS
   anyway.
11. Stop (if `proxy_mode: off`) or restart (otherwise) the Alpaca service,
    then set or unset the local proxy accordingly.

Steps 9 and 10 shell out to `sudo -n ...` (non-interactive), so they need
matching passwordless-sudo sudoers entries, e.g.:

```
your-user ALL=(root) NOPASSWD: /usr/bin/dscacheutil -flushcache
your-user ALL=(root) NOPASSWD: /usr/bin/killall -HUP mDNSResponder
your-user ALL=(root) NOPASSWD: /bin/launchctl kickstart -k system/sh.brew.unbound
```

The last line restarts unbound, via whatever `daemons.unbound`
is actually configured to run — e.g. `system/sh.brew.unbound` on current
Homebrew (verify against the actual file under `/Library/LaunchDaemons/`,
since `brew services` picks this label and it has changed across Homebrew
versions).

Without these, steps 7 and 9 just print a warning and `switch` continues;
step 10 will then fail fast if DNS genuinely isn't working yet. A system-scoped
daemon in step 0 or 6 fails fast too rather than waiting for a password —
`switch` uses `sudo -n` throughout, since nobody is watching it.

### Preflight

Step 3 above starts the VPN *before* the resolvers are repointed, and that
ordering is deliberate: the tunnel has to resolve its own gateway through the
network the machine is still on. The consequence is that the whole switch
depends on the resolvers that are configured *right now* working.

When they do not, the failure is a dead end rather than a slow path.
`openconnect` fails with `getaddrinfo failed`, the switch stops partway
through, and every subsequent attempt fails identically. The machine cannot
switch its way out.

Preflight asks the question first. It resolves:

- `dns.check_host`, if the context sets one;
- the forward proxy's own hostname, in `forward` mode;
- everything in the context's `preflight_hosts`.

If any of them fail, it hands **every** network service back to DHCP, tries
once more, and then restores the resolvers exactly as they were — always,
including on `Ctrl-C`. That second answer is the diagnosis:

| second attempt | meaning | fix |
| --- | --- | --- |
| resolves with DHCP | the network is fine, the DNS configuration is not | fix the local resolver (unbound, `macswitcher tui`), or switch to a context this network can reach |
| still fails | the problem is upstream of DNS configuration | the link itself: Wi-Fi/Ethernet, a captive portal, VPN reachability |

The DHCP attempt is a *diagnosis*, never a repair — leaving the machine on
DHCP would be a third state that is neither the old context nor the new one.
So a context that only passes via DHCP is still a failed switch; it just fails
with something you can act on.

A context that declares none of the three names is not checked. `google.com`
is a fine default for "did the switch work" *afterwards*, but as a
precondition it would refuse to switch on any network that resolves only its
own intranet.

`preflight_hosts` is where the VPN gateway belongs:

```yaml
contexts:
  work:
    preflight_hosts:
      - vpn.corp.example
```

macswitcher does not derive that name itself. On this setup it lives in
`~/.config/corp-vpn/corp-vpn.conf`, read by a shell script — an employer's
layout, which a general tool has no business knowing. As data in a context it
costs one line.

`macswitcher preflight <context>` runs exactly the same check, including the
DHCP fallback, without switching. That is the point of it: you reach for it
when a switch has *already* failed and you want the diagnosis without
triggering the failure again.

### When a switch fails

Earlier versions rolled back: on any failed step the previous context was
re-applied. That was removed, because it does not help and costs the evidence.

A switch fails *because* the machine is on a network the target context does
not match. The previous context describes a network the machine is not on
either — so in the office, rolling back to `home` restores an equally dead
setup, having spent the failure on the way. Two broken states instead of one,
and the second is harder to reason about because half of it was applied twice.

What replaces it is a record of exactly how far the switch got.

**Every switch is transcribed** to `~/Library/Logs/macswitcher-switch.log`, one
self-contained block per switch, headed:

```
=== 2026-09-04T14:31:02+02:00  switch home-vpn -> office  FAILED (18.4s)
```

so `grep FAILED ~/Library/Logs/macswitcher-switch.log` answers "what happened,
when" on its own. Below the header is the step journal — every step with `ok`,
`skipped` or `FAILED` — followed by the full terminal output. `switch` is a
short-lived command, so it never holds an fd across a `newsyslog` rename and
needs no special handling for rotation.

**A failed switch writes a snapshot automatically.** The moment a diagnostic is
needed is the moment there is no network to look up how to ask for one.

### Snapshot

```sh
macswitcher snapshot --reason 'office switch left DNS broken'
```

Collects the machine's whole network and daemon state into
`~/Library/Logs/macswitcher-snapshots/<timestamp>/`:

| path | contents |
| --- | --- |
| `report.md` | the summary — read this first; stands on its own |
| `meta.txt` | version, current context, from → to, reason |
| `switch.log` | the switch that just failed, if the snapshot came from one |
| `switch-history.log` | the five switches before it — first failure or fourth? |
| `dns-probes.txt` | each preflight/check name, resolved or not |
| `daemons/<name>.status.txt` | full state, pid, runs, last exit, detail |
| `daemons/<name>.log.txt` | last 300 lines of that daemon's log |
| `network/scutil-dns.txt` | the resolvers *actually* in effect, per interface |
| `network/per-service.txt` | DNS and proxy settings per network service |
| `network/routes.txt`, `interfaces.txt`, `listening-ports.txt` | the rest |
| `config/` | config, all contexts, generated `filter.pac` and zsh proxy rc |
| `system/uptime.txt`, `sw_vers.txt` | did this machine just wake up? |

Three properties it is built around:

- **It never mutates anything.** A diagnostic that changes things is one nobody
  dares run at the moment it is needed.
- **It never blocks for long.** Every command gets 5 seconds, not the usual 30
  — twenty commands against a broken network would otherwise take ten minutes,
  and a snapshot nobody waits for is a snapshot nobody takes.
- **It never fails as a whole.** A collector that fails records its error as
  its own content. A partial snapshot is worth a great deal; an aborted one
  nothing.

A directory rather than one file, because a snapshot is a few KB of summary and
several hundred KB of raw output — flattened into a single file the summary
drowns under `netstat -rn`. It is still one unit to share:

```sh
tar czf ~/Desktop/snap.tgz -C ~/Library/Logs/macswitcher-snapshots <timestamp>
```

Credentials embedded in URLs (`scheme://user:pass@host`) are redacted, since a
snapshot exists to be sent to somebody. The 20 most recent are kept; `newsyslog`
rotates files, not directories, so the command that creates them prunes them.

`network/scutil-dns.txt` is usually the most useful file in there. It shows the
resolvers in effect including ones a VPN installed, which `networksetup` does
not know about — and a half-finished switch most often leaves resolvers from
one context next to a proxy from the other.

## The TUI

`macswitcher tui` opens a terminal UI (built with
[Bubble Tea](https://github.com/charmbracelet/bubbletea)) showing the live
status of every daemon macswitcher cares about, refreshed automatically every
5 seconds. A header above the list summarizes the active context, its
location, the DNS resolver and forwarders currently in effect, and the proxy
mode — the "what network am I on and is it working" answer without opening
anything. Each row below it is a single line (name, running/stopped, pid,
uptime); press **enter** on a row to open a modal with its full detail
(the same information previous versions always printed inline, which is what
made long daemon lists overflow the terminal and cut off the start of the
list):

- **alpaca** — macswitcher's own launch agent (`com.schretzi.macswitcher`,
  installed by `service install`). The detail modal shows the active
  context's `proxy_mode` plus, in `forward` mode, the upstream host:port and
  whether auth is Keychain- or Kerberos-based.
- **unbound** — the detail modal shows the `forward-addr` entries currently
  in `unbound.forwarders_file`, which is what a context switch actually
  rewrites (and what the header's DNS line already summarizes).
- **kerberoskeepalive** — the detail modal shows, for the `ccache_path` of
  `KerberosKeepAlive`'s first profile, whether `klist` reports a valid,
  non-expired ticket. An invalid ticket is reported as survivable, because
  alpaca falls back to Basic against the forward proxy.
All other entries under `daemons:` become generic rows, sorted alphabetically
after these three core rows — label-less ones included. Those have no launchd
state, so they report whatever their `running_command` says (exit 0 = running)
and fall back to `no launchd job (start/stop)` without one. They show normal
launchd state and, when
configured, run `status_command` on refresh; its output appears in the detail
modal. This keeps optional tools such as VPNs, token refreshers, tunnels, and
proxies entirely configuration-driven.

Unbound and KerberosKeepAlive are not installed by macswitcher (they come from
Homebrew or an external Ansible role/script), so their launchd labels must be
configured explicitly. For unbound specifically,
the label is generated by `brew services`, not macswitcher, and it depends on
your Homebrew version — older Homebrew used `homebrew.mxcl.unbound`, current
Homebrew (6.x+) uses `sh.brew.unbound`. There is no safe default: check the
real label yourself with `ls /Library/LaunchDaemons/ | grep unbound` after
`brew services start unbound` and use whatever that file is actually named.

```yaml
daemons:
  unbound:
    label: sh.brew.unbound   # verify against /Library/LaunchDaemons/ - varies by brew version
  kerberos_keep_alive:
    label: com.example.kerberoskeepalive
  omt:
    label: com.schretzi.omt
    status_command: omt status
  vpn:
    label: com.example.vpn
    interface: utun99              # optional: enables the tunnel-up check
  tunneling:
    label: com.schretzi.tunneling
    status_command: tunneling status --json
```

Any daemon whose `label` is empty is shown as "not configured" and cannot be
controlled from the TUI. `interface` is only used by context switching after
an application named `vpn` starts or restarts; it does not change the generic
status row.
`macswitcher config validate` checks the `daemons:` block for unrecognized
keys or fields (a common source of silent typos, since unknown YAML keys are
otherwise just ignored).

By default each daemon is assumed to be a per-user LaunchAgent, loaded in the
`gui/<uid>` domain from `~/Library/LaunchAgents/<label>.plist`. Some daemons
— notably a system-wide unbound install — instead run as a LaunchDaemon in
the `system` domain from `/Library/LaunchDaemons/<label>.plist`. Set
`scope: system` for those:

```yaml
daemons:
  unbound:
    label: sh.brew.unbound   # verify: ls /Library/LaunchDaemons | grep unbound
    scope: system
```

Inspecting a system-scoped daemon's status never needs elevated privileges,
but starting, stopping, restarting, enabling, or disabling one does: those
actions run `sudo launchctl ...` interactively, suspending the TUI and
handing the real terminal to `sudo` so it can prompt for your password, then
resuming once it exits.

macswitcher execs `launchctl` **directly** under sudo, never through a shell.
That matters for exactly one reason: `sudo sh -c "launchctl ..."` makes sudo
match the command as `/bin/sh`, so no sudoers rule naming the real `launchctl`
invocation can ever apply and every action prompts for a password even with a
NOPASSWD rule in place. Earlier versions did wrap it, which is why real configs
grew `start_command`/`stop_command`/`restart_command` overrides whose only
content was the same `launchctl` call spelled out again with `sudo -n` in
front. Those overrides are no longer needed — label and `scope` are the whole
entry.

To make a system-scoped daemon's actions passwordless, write a sudoers rule
for the three commands macswitcher actually runs:

```
your-user ALL=(root) NOPASSWD: /bin/launchctl bootstrap system /Library/LaunchDaemons/sh.brew.unbound.plist
your-user ALL=(root) NOPASSWD: /bin/launchctl bootout system /Library/LaunchDaemons/sh.brew.unbound.plist
your-user ALL=(root) NOPASSWD: /bin/launchctl kickstart -k system/sh.brew.unbound
```

In the TUI the sudo is interactive (it prompts on the real terminal, with
the TUI suspended); during a `switch` it is `sudo -n`, so a missing rule fails
fast instead of hanging a switch nobody is watching on a password prompt.

Never grant NOPASSWD on `brew`. `/opt/homebrew` belongs to the logged-in user
on Apple Silicon and `brew` is a Ruby script loading more user-writable Ruby,
so such a rule hands root to anything running as that user. Homebrew documents
`sudo brew` as unsupported for the same reason — use the `launchctl kickstart`
line above instead of `brew services restart`.

**Press `?` for the full key list.** It is grouped by where each binding
applies and says what each one does to the machine, which the one-line hint
strip at the bottom of the screen cannot — there are now more than thirty
bindings across six views, and a strip that wraps is a strip nobody reads.

The everyday ones: `↑`/`↓` or `j`/`k` select a row, `enter` opens its detail,
`l` its logs, `s`/`h`/`R` start/halt/restart it, `e`/`d` enable/disable it,
`S` switches context, `D` edits the selected daemon, `C` edits the active
context, `r` refreshes now, `q`/`Esc`/`Ctrl-C` quits.

Start and halt act on the job: `launchctl bootstrap`/`bootout`, or
`kickstart`/`kill` for an entry with `control: process`. Restart is
`kickstart -k`, falling back to a start when the job is not loaded at all.
Enable and disable map to `launchctl enable`/`disable`, a persisted override
independent of whether the agent is currently loaded — so a disabled agent
stays off across reboots even with `RunAtLoad` set. Those two need a label;
they mean nothing for an entry launchd does not know.

### Editing the config from the TUI

`D` and `C` each open a **chooser** first: `D` lists every `daemons:` entry,
`C` every context, both with a one-line summary and a `+ new` row for adding
one. Pick with `enter`, `Esc` to back out.

The chooser is a separate step on purpose. Editing only whatever the cursor or
the runtime state pointed at left no way to reach a context you are not
currently in — and fixing the office context *from home* is the normal case,
since you notice it is wrong precisely when you cannot switch into it. The
daemon chooser also lists entries the main list hides for being empty, which
are exactly the ones worth opening.

A save writes **only what was edited**: a daemon edit rewrites `config.yaml`
and nothing else, a context edit rewrites that one context file and nothing
else — not `config.yaml`, which holds no contexts, and not the other contexts.
That matters because context files are often symlinks into another repository,
version-controlled and commented there; rewriting all of them to change one
daemon's label would strip every comment in two repos. A context linked in from
elsewhere is written *through* the symlink, so it stays linked.

Each field shows its config key, so the form and the file can be read against
one another, and a one-line explanation of what it does. A field left empty
writes **no key at all** rather than an empty one, so a config edited here
stays as short as a hand-written one. `x` clears a field that should not be
set; `Esc` leaves without writing anything.

Closed-set fields — `proxy_mode`, `scope`, `control` — are picked from a list
rather than typed. That is the point: `config validate` used to be where you
found out `forwrad` is not a proxy mode.

A context's four `apps:` lists are multi-select pickers offered **only the
daemons that exist and can actually perform that verb**. A labelled entry can
do all four; a label-less one offers only the verbs it has a command for, plus
restart and reload when it has the stop/start pair. A context therefore cannot
name something that cannot do what is being asked of it — which used to be
discoverable only by running the switch and watching it fail half way through.

The editor applies the same forward-mode check as `config validate` and
`proxy run`: a `forward` context with no `pac_file` and no `{{upstream_proxy}}`
is refused, because saving it would leave alpaca connecting directly while
everything on the machine points at it.

Saving normalises the file it writes and drops its comments. That is accepted
deliberately — a config the TUI can edit has to be one the TUI can write. The
extensively commented reference copy is
`onboarding/unbound-alpaca/config.yaml`.

### Halting a daemon the network depends on

`alpaca` and `unbound` carry this machine's DNS and outbound HTTP. Halting or
disabling one of them does not degrade the setup, it
disconnects the machine — including the TUI's own ability to report what
happened. Because the keymap is single-key and unmodified, and the cursor
starts on `alpaca`, one stray keystroke used to be enough to do it.

So `h` and `d` on those two rows ask first: the status line names the
daemon and what specifically breaks, and only a literal `y` proceeds. Any
other key cancels — including `Esc`, which does *not* also quit while a
confirmation is on screen. `s`, `R` and `e` never ask; they all end with the
daemon running or runnable.

### Switching context from the TUI

`S` opens a modal listing every configured context, with the cursor on — and
the name of — the active one. `Enter` switches to the selected context, `Esc`
cancels.

The switch runs as a child `macswitcher switch <context>` process and its
output is streamed into the modal, so what you read there is byte for byte
what the command prints on a terminal — and the same text is appended to
`~/Library/Logs/macswitcher-switch.log`, so closing the modal does not lose
it. While it runs, every key is ignored: a context switch rewrites DNS, the
proxy and several daemons in sequence, and interrupting it halfway leaves the
machine in a state nothing has recorded a reason for. Once it finishes,
`Enter` or `Esc` closes the modal and the list behind it is reloaded from the
rewritten config.


## Development

```sh
lefthook install       # one-time per clone: enables the gitleaks pre-commit hook
make pipeline          # fmt, lint, security (govulncheck + gosec), test, build
make docs              # regenerate command docs under docs/
```

CI (`.github/workflows/ci.yml`) mirrors `make pipeline` with separate `test`,
`lint`, `security`, and `build` jobs on every push and pull request to `main`.

### Releasing

Releases are built with [goreleaser](https://goreleaser.com) and are
manual-only, never automatic on tag push:

```sh
git tag vX.Y.Z
git push origin vX.Y.Z
```

Then go to Actions → Release → Run workflow, selecting that tag. This builds
darwin binaries, publishes a GitHub release with checksums and per-archive
[SPDX SBOMs](https://spdx.dev) (generated by [syft](https://github.com/anchore/syft)),
and updates the Homebrew cask in
[schretzi/homebrew-tap](https://github.com/schretzi/homebrew-tap) (requires
a `HOMEBREW_TAP_TOKEN` repo secret with write access to that tap repo).

## AI usage

Parts of this project's scaffolding (CI pipeline, goreleaser config, Makefile,
lefthook/gitleaks hook, and Cobra doc generator) were added with GitHub
Copilot CLI. Architecture and tool choices (GitHub Actions, goreleaser, gitleaks, Homebrew tap)
were decided jointly after researching the actual behavior of each tool
locally; the generated configuration was verified end-to-end by running the
local pipeline (`make pipeline`), a goreleaser snapshot build, and a live
gitleaks pre-commit test, rather than assumed to work.
