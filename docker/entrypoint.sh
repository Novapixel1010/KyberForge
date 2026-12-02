#!/bin/sh
# Container entrypoint: apply PUID/PGID/TZ, fix ownership of /config and the
# scratch cache, grant access to passed-through GPU devices, then drop root.
set -eu

log() { echo "[entrypoint] $*"; }

PUID="${PUID:-1000}"
PGID="${PGID:-1000}"
CACHE="${KF_CACHE_DIR:-/tmp/unmanic}"
DATA="${KF_DATA_DIR:-/config}"

if [ "$(id -u)" != "0" ]; then
  log "running as uid $(id -u); skipping PUID/PGID handling"
  exec /usr/local/bin/kyberforge "$@"
fi

# Timezone
if [ -n "${TZ:-}" ]; then
  if [ -f "/usr/share/zoneinfo/$TZ" ]; then
    ln -snf "/usr/share/zoneinfo/$TZ" /etc/localtime
    echo "$TZ" > /etc/timezone
  else
    log "WARNING: unknown TZ '$TZ', keeping $(cat /etc/timezone 2>/dev/null || echo UTC)"
  fi
fi

# Re-map the kyber user/group to PUID/PGID (non-unique ids are allowed so that
# an existing group such as 'users' (100) can be reused).
groupmod -o -g "$PGID" kyber
usermod -o -u "$PUID" -g "$PGID" kyber
log "running as kyber uid=$PUID gid=$PGID tz=${TZ:-UTC}"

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
    groupadd -o -g "$gid" "$grp"
  fi
  if ! id -nG kyber | tr ' ' '\n' | grep -qx "$grp"; then
    usermod -aG "$grp" kyber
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
