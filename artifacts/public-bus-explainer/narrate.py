"""Generate scene narration with explicit brand pronunciation; no subtitles."""
import asyncio
import json
from pathlib import Path
import edge_tts

ROOT = Path(__file__).resolve().parent

async def main():
    scenes = json.loads((ROOT / 'storyboard.json').read_text())
    for i, scene in enumerate(scenes):
        mp3 = ROOT / f'voice-{i:02}.mp3'
        metadata = ROOT / f'voice-{i:02}.json'
        settings = {
            'spoken_text': scene['voice'].replace('XACT', 'exact'),
            'voice': 'en-GB-RyanNeural',
            'rate': '+5%',
        }
        if mp3.exists() and metadata.exists() and json.loads(metadata.read_text()) == settings:
            continue
        voice = edge_tts.Communicate(settings['spoken_text'], settings['voice'], rate=settings['rate'])
        temporary = mp3.with_suffix('.pending.mp3')
        await voice.save(str(temporary))
        temporary.replace(mp3)
        metadata.write_text(json.dumps(settings, indent=2))
        print(f'Narrated scene {i + 1}/{len(scenes)}', flush=True)

if __name__ == '__main__':
    asyncio.run(main())
