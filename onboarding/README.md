
# Onboarding: a minimal macswitcher setup

The maintainer's own machine runs macswitcher wired into a large, personal
Ansible repository (unbound, Privoxy with TLS inspection, KerberosKeepAlive,
VPN tunnels, SSH port-forwarding, per-domain DNS overlays…). None of that is
required to use macswitcher for the one thing most teammates actually want:
**switch between "home" and "office" and have DNS and the corporate proxy
follow along automatically.**

This directory is a from-scratch, Ansible-free path to that. It ships plain
shell scripts and plain config files, not a role in someone else's playbook.

## What macswitcher actually needs

Reading `internal/app` rather than any one person's setup, macswitcher's own
requirements are small:

| requirement                                                                        | why                                                                          | unavoidable?                                |
| ---------------------------------------------------------------------------------- | ---------------------------------------------------------------------------- | ------------------------------------------- |
| a local DNS resolver at a fixed loopback address                                   | `dns.local_resolver` is what network services get pointed at on every switch | yes                                         |
| `alpaca` (https://github.com/samuong/alpaca) on `PATH`                             | the local forward proxy macswitcher supervises via its own LaunchAgent       | yes, if you want proxy switching at all     |
| passwordless `sudo` for `dscacheutil -flushcache` and `killall -HUP mDNSResponder` | every switch flushes the DNS cache before checking it worked                 | yes                                         |
| a corporate/forward proxy's host, port and auth                                    | only if `proxy_mode: forward` is ever used                                   | no — `direct`/`off` contexts don't need one |

Everything else — Privoxy, Kerberos, VPN, per-domain DNS overlays,
system-wide loopback aliases — is optional machinery this maintainer's own
network happens to need, not something macswitcher requires. In particular:

- Every switch rewrites unbound's forwarders file with the active context's
  `upstreams`, so per-context DNS upstreams are built in, not optional
  machinery.
- **Privoxy** exists only to add TLS-inspecting URL filtering in `direct`
  mode. Skip it entirely and `proxy_mode: direct` still works — alpaca just
  reaches the internet itself instead of through a filter.
- **A dedicated loopback alias** is still needed even for a single local
  resolver — `127.0.0.1:53` is already owned by mDNSResponder on macOS — but
  it only needs to be _one_ alias (`127.0.0.2`), not the block of a dozen
  this maintainer's machine uses for other, unrelated local services. The
  scenario below installs a small LaunchDaemon that creates just that one
  alias at boot.

## The supported scenario

[`unbound-alpaca/`](unbound-alpaca/) runs unbound as the local resolver (a
Homebrew service) and rewrites its forwarders file on every switch, so DNS
upstreams follow whichever context is active. It gives you:
`macswitcher switch home`, `macswitcher switch office`, working DNS, and the
corporate forward proxy (with Kerberos/NTLM/Basic auth) applied automatically
— the two problems this tool exists to solve.

## How to use this

1. Read [`unbound-alpaca/README.md`](unbound-alpaca/README.md).
2. Copy that scenario's directory somewhere durable (a personal dotfiles repo
   is a good place — these files are meant to be edited, not run once and
   discarded).
3. Fill in the placeholders (`corp-proxy.example.com`, `corp.example.com`,
   your username, etc.) with your actual employer's values.
4. Run `./install.sh`. It is idempotent — re-running it after editing a
   config file is the expected way to apply a change.
5. `macswitcher config validate`, then `macswitcher switch home`.

Nothing here touches the maintainer's own Ansible repository, and nothing in
that repository is required to use it.
