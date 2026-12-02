# Audio Loudness Normalizer

Applies FFmpeg's `loudnorm` filter (EBU R128) to every audio track, so quiet
dialogue and loud action scenes end up at a consistent perceived volume.

- **Video, subtitles and chapters are copied untouched.** Only audio is re-encoded.
- Works on movies (`.mkv`, `.mp4`) and music (`.mp3`, `.flac`, `.m4a`).
- Pick AAC, Opus or lossless FLAC output.

| Use case | Target |
| --- | --- |
| Streaming / home theatre | -16 LUFS |
| EBU broadcast | -23 LUFS |
