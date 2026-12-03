#!/bin/sh
# Container entrypoint: apply PUID/PGID/TZ, fix ownership of /config and the
# scratch cache, grant access to passed-through GPU devices, then drop root.
set -eu

log() { echo "[entrypoint] $*"; }

PUID="${PUID:-1000}"
PGID="${PGID:-1000}"
CACHE="${KF_CACHE_DIR:-/tmp/unmanic}"
DATA="${KF_DATA_DIR:-/config}"

# ---------- custom CA certificate ----------
# One option: CUSTOM_CA_CERT = path of one PEM file in a read-only mount, e.g.
#   environment: [CUSTOM_CA_CERT=/certs/homelab-root.pem]
#   volumes:     [./certs:/certs:ro]
# Several CAs? Put them all in that one file. The CA is added ON TOP of the
# public roots, so internal HTTPS and GitHub/proxy.golang.org both work.
CA_MANAGED=/usr/local/share/ca-certificates/kyberforge
SYS_BUNDLE=/etc/ssl/certs/ca-certificates.crt

setup_ca() {
  stray="$(find /usr/local/share/ca-certificates -type f \( -name '*.crt' -o -name '*.pem' \) ! -path "$CA_MANAGED/*" 2>/dev/null | head -n 3 | tr '\n' ' ')"
  if [ -n "$stray" ]; then
    log "WARNING: certificates mounted in /usr/local/share/ca-certificates are not used ($stray). Use CUSTOM_CA_CERT=/certs/<your-ca>.pem with ./certs:/certs:ro instead."
  fi
  if [ -n "${SSL_CERT_FILE:-}" ] && [ "$SSL_CERT_FILE" != "$SYS_BUNDLE" ]; then
    log "WARNING: SSL_CERT_FILE=$SSL_CERT_FILE replaces the public roots (GitHub plugin repos would fail). Remove it and use CUSTOM_CA_CERT=/certs/<your-ca>.pem instead."
  fi
  ca="${CUSTOM_CA_CERT:-}"
  [ -n "$ca" ] || return 0
  case "$ca" in
    *"-----BEGIN"* | *,*)
      log "ERROR: CUSTOM_CA_CERT must be the path of one PEM file (e.g. /certs/homelab-root.pem with ./certs:/certs:ro); not using it"
      return 0 ;;
  esac
  if [ -d "$ca" ]; then
    log "ERROR: CUSTOM_CA_CERT=$ca is a directory; point it at the PEM file inside, e.g. ${ca%/}/homelab-root.pem"
    return 0
  fi
  if [ ! -r "$ca" ]; then
    log "ERROR: CUSTOM_CA_CERT=$ca not found or not readable (is ./certs mounted at /certs?)"
    return 0
  fi

  # Split the file into one certificate per .crt (as update-ca-certificates expects) and check each.
  CA_WORK="$(mktemp -d /tmp/kf-ca.XXXXXX)"
  awk -v d="$CA_WORK" '
    /-----BEGIN CERTIFICATE-----/ { n++; f = sprintf("%s/custom-ca-%02d.crt", d, n) }
    f { print > f }
    /-----END CERTIFICATE-----/ { close(f); f = "" }' "$ca"
  n=0
  for f in "$CA_WORK"/*.crt; do
    [ -f "$f" ] || continue
    if ! subj="$(openssl x509 -in "$f" -noout -subject 2>/dev/null)"; then
      log "WARNING: skipping an invalid certificate in $ca"
      rm -f "$f"
      continue
    fi
    end="$(openssl x509 -in "$f" -noout -enddate 2>/dev/null | sed 's/notAfter=//')"
    openssl x509 -in "$f" -noout -checkend 0 >/dev/null 2>&1 || log "WARNING: CA certificate ${subj#subject=} EXPIRED on $end"
    log "trusting custom CA: ${subj#subject=} (expires $end)"
    n=$((n + 1))
  done
  if [ "$n" -eq 0 ]; then
    log "ERROR: $ca contains no PEM certificate (convert a DER file first: openssl x509 -inform der -in ca.cer -out homelab-root.pem)"
    rm -rf "$CA_WORK"
    return 0
  fi

  # Normal case: add to the system store (needs root and a writable /etc/ssl).
  if [ "$(id -u)" = "0" ] && mkdir -p "$CA_MANAGED" 2>/dev/null && rm -f "$CA_MANAGED"/*.crt 2>/dev/null \
     && cp "$CA_WORK"/*.crt "$CA_MANAGED"/ 2>/dev/null && update-ca-certificates --fresh >/tmp/kf-ca-update.log 2>&1; then
    log "added $n custom CA certificate(s) from $ca to the system trust store; public roots are kept"
    rm -rf "$CA_WORK"
    return 0
  fi

  # Running without root or with a read-only root filesystem: build a merged
  # bundle (system roots + custom CA) and point SSL_CERT_FILE at it.
  bundle="$DATA/ca-bundle.pem"
  if ! { mkdir -p "$DATA" && : > "$bundle"; } 2>/dev/null; then
    bundle="/tmp/kyberforge-ca-bundle.pem"
  fi
  { cat "$SYS_BUNDLE" 2>/dev/null || true; for f in "$CA_WORK"/*.crt; do cat "$f"; echo; done; } > "$bundle"
  chmod 0644 "$bundle" 2>/dev/null || true
  export SSL_CERT_FILE="$bundle"
  export KF_CA_BUNDLE_MERGED=1
  log "system trust store not writable (non-root or read-only); using merged bundle $bundle (public roots + $n custom CA certificate(s))"
  rm -rf "$CA_WORK"
}

if [ "$(id -u)" != "0" ]; then
  log "running as uid $(id -u); skipping PUID/PGID handling"
  setup_ca
  exec /usr/local/bin/kyberforge "$@"
fi

setup_ca

# Timezone
if [ -n "${TZ:-}" ]; then
  if [ -f "/usr/share/zoneinfo/$TZ" ]; then
    # Go reads TZ itself; /etc/localtime is for other tools. A read-only root
    # filesystem only loses the latter, so don't abort on it.
    { ln -snf "/usr/share/zoneinfo/$TZ" /etc/localtime && echo "$TZ" > /etc/timezone; } 2>/dev/null \
      || log "note: /etc is read-only; TZ=$TZ still applies to KyberForge"
  else
    log "WARNING: unknown TZ '$TZ', keeping $(cat /etc/timezone 2>/dev/null || echo UTC)"
  fi
fi

# Re-map the kyber user/group to PUID/PGID (non-unique ids are allowed so that
# an existing group such as 'users' (100) can be reused).
if groupmod -o -g "$PGID" kyber 2>/dev/null && usermod -o -u "$PUID" -g "$PGID" kyber 2>/dev/null; then
  log "running as kyber uid=$PUID gid=$PGID tz=${TZ:-UTC}"
else
  # Read-only root filesystem: /etc/passwd can't change. Use `user: "PUID:PGID"`
  # in Compose instead (the entrypoint then runs without root).
  PUID="$(id -u kyber)"; PGID="$(id -g kyber)"
  log "WARNING: cannot re-map kyber to PUID/PGID (read-only /etc?); running as uid=$PUID gid=$PGID. With read_only: true, set user: \"UID:GID\" instead."
fi

# Ownership of app-managed volumes. /config is small; the cache only needs its
# top level fixed (job directories are recreated per job).
mkdir -p "$DATA" "$CACHE"
chown -R kyber:kyber "$DATA"
chown kyber:kyber "$CACHE"
find "$CACHE" -mindepth 1 -maxdepth 2 ! -user "$PUID" -exec chown -R kyber:kyber {} + 2>/dev/null || true

# GPU devices: join whatever group owns each render/NVIDIA device node, since
# render group ids differ between host distributions.
for dev in /dev/dri/renderD* /dev/dri/card* /dev/nvidia*; do
  [ -e "$dev" ] || continue
  gid="$(stat -c %g "$dev")"
  if [ "$gid" = "0" ]; then
    if [ "$(stat -c %a "$dev" | cut -c3)" -lt 6 ] 2>/dev/null; then
      log "WARNING: $dev is owned by root:root without world rw; hardware encoding may fail"
    fi
    continue
  fi
  grp="$(getent group "$gid" | cut -d: -f1 || true)"
  if [ -z "$grp" ]; then
    grp="hostgpu$gid"
    groupadd -o -g "$gid" "$grp" 2>/dev/null || { log "WARNING: cannot add group for $dev (read-only /etc)"; continue; }
  fi
  if ! id -nG kyber | tr ' ' '\n' | grep -qx "$grp"; then
    usermod -aG "$grp" kyber 2>/dev/null || { log "WARNING: cannot grant $dev access (read-only /etc); use group_add in Compose"; continue; }
    log "granted access to $dev via group $grp ($gid)"
  fi
done

# Surface (but don't block on) unwritable media mounts. Remote nodes stream
# files over HTTP and don't mount the library, so only check the coordinator.
for d in /media/files /media/movies; do
  [ "${KF_MODE:-serve}" = "node" ] && break
  if [ -d "$d" ] && ! gosu kyber test -w "$d"; then
    log "WARNING: $d is not writable by uid $PUID; check host permissions or PUID/PGID"
  fi
done

exec gosu kyber /usr/local/bin/kyberforge "$@"
