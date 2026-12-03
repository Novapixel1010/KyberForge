#!/bin/sh
# Container entrypoint: apply PUID/PGID/TZ, fix ownership of /config and the
# scratch cache, grant access to passed-through GPU devices, then drop root.
set -eu

log() { echo "[entrypoint] $*"; }

PUID="${PUID:-1000}"
PGID="${PGID:-1000}"
CACHE="${KF_CACHE_DIR:-/tmp/unmanic}"
DATA="${KF_DATA_DIR:-/config}"

# ---------- custom CA certificates ----------
# Trust homelab/internal CAs IN ADDITION to the public roots, so internal
# services (e.g. https://movierip.example.com) and public HTTPS (GitHub plugin
# repositories, proxy.golang.org) both work. Sources:
#   CUSTOM_CA_CERT   PEM file, directory, comma-separated list, or inline PEM
#   /usr/local/share/ca-certificates/**  *.crt, *.pem or *.cer files you mount there
#   SSL_CERT_FILE    if it points at your CA file, it is merged into the system
#                    bundle and re-pointed (on its own it would REPLACE the public roots)
CA_DIR=/usr/local/share/ca-certificates
CA_MANAGED="$CA_DIR/kyberforge"
SYS_BUNDLE=/etc/ssl/certs/ca-certificates.crt

ca_split() { # $1 = PEM file, $2 = label → one certificate per .crt file in $CA_WORK
  awk -v d="$CA_WORK" -v b="$2" '
    /-----BEGIN CERTIFICATE-----/ { n++; f = sprintf("%s/%s-%02d.crt", d, b, n) }
    f { print > f }
    /-----END CERTIFICATE-----/ { close(f); f = "" }
    END { exit (n == 0) }' "$1"
}

ca_add() { # $1 = file or directory
  if [ -d "$1" ]; then
    for f in "$1"/*.crt "$1"/*.pem "$1"/*.cer; do [ -f "$f" ] && ca_add "$f"; done
    return 0
  fi
  if [ ! -r "$1" ]; then
    log "WARNING: CA certificate $1 not found or not readable"
    return 0
  fi
  label="$(basename "$1" | sed 's/\.[^.]*$//; s/[^A-Za-z0-9_.-]/_/g')"
  ca_split "$1" "$label" || log "WARNING: $1 has no PEM certificate (convert DER first: openssl x509 -inform der -in ca.cer -out ca.crt)"
}

setup_ca() {
  CA_WORK="$(mktemp -d /tmp/kf-ca.XXXXXX)"
  repoint=""
  custom="${CUSTOM_CA_CERT:-}"
  case "$custom" in
    *"-----BEGIN"*) printf '%s\n' "$custom" > "$CA_WORK/inline.pem"; ca_add "$CA_WORK/inline.pem"; rm -f "$CA_WORK/inline.pem" ;;
    "") ;;
    *) for p in $(printf '%s' "$custom" | tr ',' ' '); do ca_add "$p"; done ;;
  esac
  # update-ca-certificates only reads *.crt; import .pem/.cer files mounted there too
  if [ -d "$CA_DIR" ]; then
    find "$CA_DIR" -type f \( -name '*.pem' -o -name '*.cer' \) ! -path "$CA_MANAGED/*" 2>/dev/null | while read -r f; do ca_add "$f"; done
  fi
  if [ -n "${SSL_CERT_FILE:-}" ] && [ "$SSL_CERT_FILE" != "$SYS_BUNDLE" ] && [ -f "$SSL_CERT_FILE" ]; then
    ca_add "$SSL_CERT_FILE"
    repoint=1
  fi
  mounted_crt="$(find "$CA_DIR" -type f -name '*.crt' ! -path "$CA_MANAGED/*" 2>/dev/null || true)"

  # Validate and describe what will be trusted.
  n=0
  for f in "$CA_WORK"/*.crt; do
    [ -f "$f" ] || continue
    if ! subj="$(openssl x509 -in "$f" -noout -subject 2>/dev/null)"; then
      log "WARNING: skipping invalid certificate from $(basename "$f")"
      rm -f "$f"
      continue
    fi
    end="$(openssl x509 -in "$f" -noout -enddate 2>/dev/null | sed 's/notAfter=//')"
    if ! openssl x509 -in "$f" -noout -checkend 0 >/dev/null 2>&1; then
      log "WARNING: CA certificate ${subj#subject=} EXPIRED on $end"
    fi
    log "trusting custom CA: ${subj#subject=} (expires $end)"
    n=$((n + 1))
  done
  for f in $mounted_crt; do
    log "trusting mounted CA file: $f"
    n=$((n + 1))
  done
  if [ "$n" -eq 0 ]; then
    rm -rf "$CA_WORK"
    return 0
  fi

  # Preferred: add them to the system store (needs root and a writable /etc/ssl).
  if [ "$(id -u)" = "0" ] && mkdir -p "$CA_MANAGED" 2>/dev/null && rm -f "$CA_MANAGED"/*.crt 2>/dev/null; then
    if { [ -z "$(ls "$CA_WORK"/*.crt 2>/dev/null)" ] || cp "$CA_WORK"/*.crt "$CA_MANAGED"/; } && update-ca-certificates --fresh >/tmp/kf-ca-update.log 2>&1; then
      log "added $n custom CA certificate(s) to the system trust store ($SYS_BUNDLE); public roots are kept"
      if [ -n "$repoint" ]; then
        log "SSL_CERT_FILE pointed at a single CA file; merged it into the system bundle and re-pointed SSL_CERT_FILE=$SYS_BUNDLE"
        export SSL_CERT_FILE="$SYS_BUNDLE"
      fi
      rm -rf "$CA_WORK"
      return 0
    fi
    log "WARNING: update-ca-certificates failed: $(tail -n 3 /tmp/kf-ca-update.log 2>/dev/null | tr '\n' ' ')"
  fi

  # Fallback (non-root, read-only root filesystem or read-only CA mount):
  # build a merged bundle = system roots + custom CAs and point SSL_CERT_FILE at it.
  bundle="$DATA/ca-bundle.pem"
  if ! { mkdir -p "$DATA" && : > "$bundle"; } 2>/dev/null; then
    bundle="/tmp/kyberforge-ca-bundle.pem"
  fi
  {
    cat "$SYS_BUNDLE" 2>/dev/null || true
    for f in $mounted_crt "$CA_WORK"/*.crt; do [ -f "$f" ] && cat "$f" && echo; done
  } > "$bundle"
  chmod 0644 "$bundle" 2>/dev/null || true
  export SSL_CERT_FILE="$bundle"
  export KF_CA_BUNDLE_MERGED=1
  log "system trust store not writable; using merged bundle SSL_CERT_FILE=$bundle (system roots + $n custom CA certificate(s))"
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
