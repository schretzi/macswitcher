#!/usr/bin/env bash
# Installs the "Unbound + Alpaca" minimal macswitcher setup: no Privoxy, no
# Kerberos daemon. Unbound resolver (its default upstreams rewritten by
# macswitcher on every switch) + alpaca forward proxy, switching between
# "home" (direct) and "office" (forward)
# contexts.
#
# Idempotent: re-run after editing config.yaml/contexts/*.yaml/unbound.conf to
# apply changes. Existing files are backed up with a timestamp suffix, never
# silently overwritten.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=../lib/common.sh
source "${SCRIPT_DIR}/../lib/common.sh"

onboarding_require_macos
onboarding_require_brew

echo "== 1/7: installing macswitcher and alpaca =="
onboarding_brew_install schretzi/tap/macswitcher samuong/alpaca/alpaca unbound

# Resolved once, up front: step 4 chowns a directory to this user and step
# 7 writes sudoers rules naming them, so both need it.
CURRENT_USER="$(onboarding_current_user)"
BREW_PREFIX="$(brew --prefix)"
UNBOUND_CONF="${BREW_PREFIX}/etc/unbound/unbound.conf"
UNBOUND_FORWARDERS="${BREW_PREFIX}/etc/unbound/conf.d/forwarders.conf"
MACSWITCHER_CFG="${HOME}/.config/macswitcher/config.yaml"
MACSWITCHER_CTX_DIR="${HOME}/.config/macswitcher/contexts"

echo "== 2/7: creating the 127.0.0.2 loopback alias (127.0.0.1:53 is taken by mDNSResponder) =="
onboarding_install_loopback_alias "com.macswitcher.onboarding.localhost-alias" "127.0.0.2"

echo "== 3/7: installing Unbound config (permanent forward-zones + include of the file macswitcher rewrites) =="
# root:wheel, because unbound reads this as root - see
# onboarding_install_root_file. That also means editing it later needs sudo;
# the closing instructions say so.
onboarding_install_root_file "${SCRIPT_DIR}/unbound.conf" "${UNBOUND_CONF}" 0644
if grep -q 'CHANGE-ME' "${UNBOUND_CONF}"; then
  echo "warning: ${UNBOUND_CONF} still has CHANGE-ME placeholders - edit it" \
    "(sudo required), then re-run this script" >&2
fi

echo "== 4/7: seeding the forwarders file unbound.conf includes, so unbound has something to load before the first switch =="
# conf.d stays owned by the login user on purpose, and this is the one place
# the hardening above deliberately stops.
#
# macswitcher rewrites forwarders.conf on every switch, unprivileged - that is
# its whole job. So this directory has to be writable by that user, which means
# a process running as them can put unbound directives in there. Closing that
# too would need a setuid helper or a sudoers rule for the write, and a
# passwordless rule that writes an arbitrary file as root is strictly worse
# than what it would be protecting against.
#
# What the step above DOES buy: unbound.conf itself - which carries the
# permanent forward-zones, the access-control and the include line - can no
# longer be swapped out without sudo, and conf.d can no longer be replaced by a
# symlink, because its parent is root-owned.
sudo mkdir -p "$(dirname "${UNBOUND_FORWARDERS}")"
sudo chown "${CURRENT_USER}" "$(dirname "${UNBOUND_FORWARDERS}")"
sudo chmod 0755 "$(dirname "${UNBOUND_FORWARDERS}")"
if [[ ! -f "${UNBOUND_FORWARDERS}" ]]; then
  printf 'forward-zone:\n  name: "."\n  forward-addr: 9.9.9.9\n  forward-addr: 1.1.1.1\n' > "${UNBOUND_FORWARDERS}"
  chmod 0644 "${UNBOUND_FORWARDERS}"
fi

echo "== 5/7: starting Unbound as a system service (needs sudo to bind port 53) =="
sudo brew services start unbound

# brew services' launchd label has changed across Homebrew versions
# (homebrew.mxcl.unbound on older Homebrew, sh.brew.unbound on 6.x+) -
# detect whatever this machine's Homebrew actually wrote instead of
# hardcoding one, so config.yaml's daemons.unbound and the sudoers rules
# below always match what's really on disk.
UNBOUND_LABEL="$(ls /Library/LaunchDaemons 2>/dev/null | grep -i unbound | head -1 | sed 's/\.plist$//')"
if [[ -z "${UNBOUND_LABEL}" ]]; then
  echo "warning: could not find unbound's LaunchDaemon under /Library/LaunchDaemons" \
    "(check 'brew services list') - defaulting to sh.brew.unbound, fix" \
    "daemons.unbound.label in config.yaml by hand if that's wrong" >&2
  UNBOUND_LABEL="sh.brew.unbound"
fi
UNBOUND_PLIST="/Library/LaunchDaemons/${UNBOUND_LABEL}.plist"

echo "== 6/7: installing macswitcher config and contexts =="
# 0600, matching what macswitcher's own `config init` writes (saveConfig in
# internal/app/config.go). These files name the Keychain service and account
# holding the proxy password, the corporate proxy and the internal resolvers -
# no password, but nothing another account on the machine needs either. Two
# places writing the same files with different modes is how the stricter one
# quietly stops being true.
onboarding_install_file "${SCRIPT_DIR}/config.yaml" "${MACSWITCHER_CFG}" 0600
sed -i '' "s#sh\.brew\.unbound#${UNBOUND_LABEL}#g" "${MACSWITCHER_CFG}"
onboarding_install_file "${SCRIPT_DIR}/contexts/home.yaml" "${MACSWITCHER_CTX_DIR}/home.yaml" 0600
onboarding_install_file "${SCRIPT_DIR}/contexts/office.yaml" "${MACSWITCHER_CTX_DIR}/office.yaml" 0600
if grep -q 'CHANGE-ME' "${MACSWITCHER_CTX_DIR}/office.yaml"; then
  echo "warning: ${MACSWITCHER_CTX_DIR}/office.yaml still has CHANGE-ME placeholders" \
    "- edit it before 'macswitcher switch office'" >&2
fi

echo "== 7/7: sudoers rules (DNS cache flush + unbound restart/TUI control) =="
onboarding_write_sudoers_rule "macswitcher-dns-flush" \
  "${CURRENT_USER} ALL=(root) NOPASSWD: /usr/bin/dscacheutil -flushcache
${CURRENT_USER} ALL=(root) NOPASSWD: /usr/bin/killall -HUP mDNSResponder"
# Only /bin/launchctl, never `brew`.
#
# A NOPASSWD rule on ${BREW_PREFIX}/bin/brew would be a local root hole, not a
# convenience: /opt/homebrew belongs to the logged-in user on Apple Silicon,
# and brew is a Ruby script loading more user-writable Ruby, so anything
# running as this user could rewrite it and be root at the next switch.
# Homebrew documents `sudo brew` as unsupported for the same reason.
#
# launchctl is root-owned and these three argv forms are exact matches, so the
# rule grants precisely three operations on one daemon and nothing else. The
# `kickstart` line does double duty: it covers both `switch` (which restarts
# the daemons a context names under apps.restart) and the TUI's R key. The
# bootstrap/bootout pair covers the TUI's s and h keys.
onboarding_write_sudoers_rule "macswitcher-unbound-restart" \
  "${CURRENT_USER} ALL=(root) NOPASSWD: /bin/launchctl bootstrap system ${UNBOUND_PLIST}
${CURRENT_USER} ALL=(root) NOPASSWD: /bin/launchctl bootout system ${UNBOUND_PLIST}
${CURRENT_USER} ALL=(root) NOPASSWD: /bin/launchctl kickstart -k system/${UNBOUND_LABEL}"

echo "== registering the macswitcher LaunchAgent (supervises alpaca) =="
macswitcher service install

cat <<EOF

Done. Next steps:
1. Edit the two files still holding CHANGE-ME placeholders:
     sudoedit ${UNBOUND_CONF}       (root-owned: unbound reads it as root)
     \$EDITOR ${MACSWITCHER_CTX_DIR}/office.yaml
   office.yaml needs forwarder_proxy.pac_file as well as proxy_server - a
   forward context with no PAC leaves alpaca with no upstream at all, and
   'macswitcher config validate' now fails on exactly that.
2. sudo launchctl kickstart -k system/${UNBOUND_LABEL}   (after editing unbound.conf)
   Not 'sudo brew services restart': brew is a Ruby script in a
   user-writable prefix, so running it as root is a privilege boundary
   nobody should cross. The sudoers rule installed above covers this
   exact launchctl line, so it needs no password.
3. macswitcher proxy password-set       (stores the office proxy password in Keychain)
4. macswitcher config validate
5. macswitcher switch home
EOF

