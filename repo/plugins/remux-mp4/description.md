# Remux to MP4

Repackages video into an **MP4 container without re-encoding**. Video and audio
streams are copied bit-for-bit, so a remux finishes in seconds and loses no quality.

Use it when your players (smart TVs, browsers, phones) direct-play MP4 but
transcode MKV.

## What it does

- Copies the first video stream and all audio streams
- Optionally converts **text** subtitles (SRT/ASS) to `mov_text`
- Moves the MP4 index to the front (`+faststart`) so streaming starts instantly

## Limitations

- Image-based subtitles (PGS, VobSub) can't be stored in MP4. Choose **Remove** if your files have them.
- Codecs MP4 can't hold (for example TrueHD audio) make the remux fail with FFmpeg's explicit error in the job log.
