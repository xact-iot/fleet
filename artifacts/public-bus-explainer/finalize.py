"""Decode the revised delivery and verify it has no subtitle tracks or sidecar."""
import subprocess
from pathlib import Path
import imageio_ffmpeg

root = Path(__file__).resolve().parent
ffmpeg = imageio_ffmpeg.get_ffmpeg_exe()
video = root / 'xact-bus-explainer-v2.mp4'
decoded = subprocess.run([ffmpeg, '-hide_banner', '-i', str(video), '-f', 'null', '-'],
                         capture_output=True, text=True, check=True)
assert 'Subtitle:' not in decoded.stderr, 'Unexpected subtitle track'
assert not list(root.glob('*.srt')), 'Unexpected external subtitle file'
(root / 'verification.txt').write_text(decoded.stderr)
print(f'Decoded the full revised MP4 successfully; no subtitles: {video.stat().st_size / 1e6:.1f} MB')
print(decoded.stderr[:1800])
