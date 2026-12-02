#!/usr/bin/env bash
set -euo pipefail

base="$(basename "$KF_INPUT")"
ext="${base##*.}"
out="$KF_WORKDIR/$base"
codec="${KF_CFG_CODEC:-aac}"
I="${KF_CFG_TARGET_LUFS:--16}"
TP="${KF_CFG_TRUE_PEAK:--1.5}"

case "$ext" in
  mp3) codec=libmp3lame ;;
  flac) codec=flac ;;
esac
br=()
[ "$codec" != "flac" ] && br=(-b:a "${KF_CFG_BITRATE:-192k}")

echo "KF stage normalizing"
echo "KF log info loudnorm I=$I TP=$TP codec=$codec"
ffmpeg -hide_banner -nostdin -y -loglevel error -nostats -progress pipe:1 \
  -i "$KF_INPUT" -map 0 -c copy -af "loudnorm=I=${I}:TP=${TP}:LRA=11" -c:a "$codec" "${br[@]}" "$out" \
  | awk -F= -v d="${KF_DURATION:-0}" '$1=="out_time_us" && d>0 && $2>0 { printf "KF progress %.4f\n", $2/1e6/d; fflush() }'

echo "KF progress 1"
printf 'KF result {"output":"%s","note":"normalized to %s LUFS"}\n' "$base" "$I"
