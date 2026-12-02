#!/usr/bin/env bash
# KyberForge plugin protocol: print "KF stage|progress|log|result ..." on stdout.
set -euo pipefail

base="$(basename "$KF_INPUT")"
name="${base%.*}.mp4"
out="$KF_WORKDIR/$name"

args=(-map 0:v -map '0:a?')
if [ "${KF_CFG_SUBTITLES:-drop}" = "mov_text" ]; then
  args+=(-map '0:s?' -c:s mov_text)
fi
[ "${KF_CFG_FASTSTART:-true}" = "true" ] && args+=(-movflags +faststart)

echo "KF stage remuxing"
echo "KF log info remuxing $base -> $name (streams copied, no re-encode)"
ffmpeg -hide_banner -nostdin -y -loglevel error -nostats -progress pipe:1 \
  -i "$KF_INPUT" "${args[@]}" -c:v copy -c:a copy "$out" \
  | awk -F= -v d="${KF_DURATION:-0}" '$1=="out_time_us" && d>0 && $2>0 { printf "KF progress %.4f\n", $2/1e6/d; fflush() }'

echo "KF progress 1"
printf 'KF result {"output":"%s","note":"remuxed to MP4 without re-encoding"}\n' "$name"
