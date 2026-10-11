"""Rebuild the XACT Bus explainer. Pillow motion graphics; H.264/AAC MP4.

Temporary dependencies: imageio-ffmpeg, edge-tts (narration only).
PYTHONPATH=/tmp/publicbus-video-deps <bundled-python> render.py
"""
import json
import math
import subprocess
import wave
from pathlib import Path

import imageio_ffmpeg
import numpy as np
from PIL import Image, ImageDraw, ImageFont

ROOT = Path(__file__).resolve().parent
W, H, FPS, SR = 1920, 1080, 24, 48000
PACE = 1.08  # About 8.5% slower than the first cut's 1.18 playback multiplier.
FFMPEG = imageio_ffmpeg.get_ffmpeg_exe()
NAVY = '#081a2c'
WHITE = '#f5f9fc'
MINT = '#69e3bb'
MUTED = '#a9bed1'
AMBER = '#ffd087'
INK = '#153247'
FONTROOT = Path('/usr/share/fonts/truetype/noto')
FONTS = {}

def font(size, bold=False):
    key = size, bold
    if key not in FONTS:
        FONTS[key] = ImageFont.truetype(str(FONTROOT / f'NotoSansDisplay-{"Bold" if bold else "Regular"}.ttf'), size)
    return FONTS[key]

def text(d, xy, value, size=28, color=WHITE, bold=False):
    d.text(xy, value, font=font(size, bold), fill=color, anchor='lt')

def roundbox(d, box, fill, radius=22, outline=None, width=1):
    d.rounded_rectangle(tuple(int(v) for v in box), radius, fill, outline, width)

def pill(d, x, y, value, color=MINT, fill='#143b3d', size=23):
    tw = d.textlength(value, font=font(size, True))
    roundbox(d, (x, y, x + tw + 36, y + 48), fill, 24)
    text(d, (x + 18, y + 10), value, size, color, True)
    return tw + 36

def brand(d, x=96, y=57, large=False):
    s = 1.4 if large else 1
    bx, by = x, y
    roundbox(d, (bx, by, bx+48*s, by+43*s), MINT, int(9*s))
    d.rectangle((bx+10*s, by+9*s, bx+38*s, by+23*s), fill=NAVY)
    for dx in [12, 36]:
        d.ellipse((bx+(dx-4)*s, by+38*s, bx+(dx+4)*s, by+46*s), fill=MINT)
    text(d, (x+67*s, y-3), 'XACT Bus', int(37*s), WHITE, True)

def arrow(d, x, y, bearing, color=MINT, size=24):
    angle = math.radians(bearing)
    coords = [(0,-size), (size*.68,size*.70), (0,size*.33), (-size*.68,size*.70)]
    pts = [(x+px*math.cos(angle)-py*math.sin(angle), y+px*math.sin(angle)+py*math.cos(angle)) for px,py in coords]
    d.polygon(pts, fill=color)

ROUTES = [
    [(.11,.77),(.26,.77),(.26,.56),(.43,.56),(.43,.32),(.64,.32),(.64,.15),(.85,.15)],
    [(.13,.24),(.33,.24),(.33,.44),(.72,.44),(.72,.78),(.89,.78)],
]

def point_on(points, p):
    lengths = [math.dist(a,b) for a,b in zip(points,points[1:])]
    remaining = p * sum(lengths)
    for i, distance in enumerate(lengths):
        if remaining <= distance or i == len(lengths)-1:
            a,b = points[i:i+2]
            u = min(1,remaining/distance)
            return a[0]+(b[0]-a[0])*u, a[1]+(b[1]-a[1])*u, math.degrees(math.atan2(b[0]-a[0], -(b[1]-a[1])))
        remaining -= distance

def map_art(d, box, u, light=False, multiple=True, labels=True):
    x,y,w,h = box
    base = '#eaf1f3' if light else '#102c40'
    street = '#d1dfe5' if light else '#254256'
    block = '#dde8eb' if light else '#17364b'
    roundbox(d, (x,y,x+w,y+h), base, 20)
    # A deliberately schematic town map, avoiding claims about real geography.
    for i in range(1,9):
        xx = x+w*i/10
        d.line((xx,y+20,xx,y+h-20), fill=street, width=7 if light else 5)
    for j in range(1,7):
        yy = y+h*j/8
        d.line((x+20,yy,x+w-20,yy), fill=street, width=7 if light else 5)
    for i,j in [(1,1),(3,2),(5,4),(7,5),(1,5)]:
        roundbox(d, (x+w*i/10+12,y+h*j/8+12,x+w*(i+1)/10-12,y+h*(j+1)/8-12), block, 9)
    d.polygon([(x+w*.82,y+h),(x+w,y+h),(x+w,y+h*.46),(x+w*.93,y+h*.6)],fill='#bddce4' if light else '#0c2336')
    if labels:
        text(d,(x+24,y+20),'ILLUSTRATIVE NETWORK',19,INK if light else MUTED,True)
    for ri, route in enumerate(ROUTES[:2 if multiple else 1]):
        pts = [(x+w*a,y+h*b) for a,b in route]
        color = '#087b70' if light and ri==0 else (MINT if ri==0 else AMBER)
        d.line(pts, fill=color, width=10 if w>500 else 8, joint='curve')
        for px,py in pts[::2]:
            d.ellipse((px-8,py-8,px+8,py+8), fill=WHITE, outline=color,width=3)
        fraction = (.08+.77*u) if ri==0 else (.15+.60*u)
        px,py,heading = point_on(pts,fraction)
        d.ellipse((px-34,py-34,px+34,py+34),fill='#194c51' if not light else '#c9eee3')
        arrow(d,px,py,heading,color,26)
        if labels:
            pill(d,px+23,py+12,'B204' if ri==0 else 'B118',WHITE,'#24495b',19)

def panel(d, label):
    roundbox(d,(930,178,1832,862),'#0d2539',30, '#244257',2)
    text(d,(966,204),label,22,MUTED,True)
    d.ellipse((1783,210,1796,223),fill=MINT)

def phone(d, u, mode='drive'):
    x,y,w,h = 1155,231,461,600
    roundbox(d,(x-12,y-12,x+w+12,y+h+12),'#030e18',46,'#365568',3)
    roundbox(d,(x,y,x+w,y+h),'#f5f7fa',34)
    text(d,(x+25,y+17),'09:41',19,INK,True)
    d.line((x+w-54,y+30,x+w-31,y+30),fill=INK,width=5)
    if mode=='prepare':
        text(d,(x+25,y+64),'Prepare trip',30,INK,True)
        fields = [('Bus ID','B204'),('Route','12 · Harbor'),('Service date','Today'),('Scheduled departure','14:00 · Central Station')]
        for i,(label,value) in enumerate(fields):
            yy=y+124+i*83
            text(d,(x+25,yy),label,18,'#617689')
            roundbox(d,(x+24,yy+25,x+w-24,yy+72),'#ffffff',8,'#c5d5df',2)
            text(d,(x+38,yy+34),value,23,INK)
        text(d,(x+26,y+468),'Suggested fields remain editable',19,'#426478')
        roundbox(d,(x+25,y+515,x+w-25,y+570),'#176c60',16)
        text(d,(x+136,y+528),'Start trip',25,WHITE,True)
        if u>.64:
            pulse=12+7*math.sin(u*25)
            cx,cy=x+w-62,y+542
            d.ellipse((cx-pulse,cy-pulse,cx+pulse,cy+pulse),outline=MINT,width=3)
    else:
        text(d,(x+25,y+63),'1 min late',40,INK,True)
        text(d,(x+26,y+116),'Route 12 · Central Station',20,'#527185')
        map_art(d,(x+14,y+162,w-28,336),u,True,False,False)
        roundbox(d,(x+28,y+521,x+w-28,y+573),'#e1ecef',13)
        text(d,(x+45,y+532),'Harbor service     ·     Bus B204',22,INK,True)

def bullets(d, values, x=99, y=598):
    for i,value in enumerate(values):
        d.ellipse((x,y+i*67+7,x+13,y+i*67+20),fill=MINT)
        text(d,(x+29,y+i*67),value,27,MUTED)

def art(d, kind, u):
    if kind=='hero':
        panel(d,'ONE SERVICE. THREE PERSPECTIVES.')
        map_art(d,(958,265,846,432),u)
        for x,label in [(963,'Drivers'),(1220,'Operators'),(1511,'Passengers')]:
            pill(d,x,751,label,WHITE,'#203e52',25)
    elif kind=='cost':
        panel(d,'AN AFFORDABLE WAY TO BEGIN')
        phone(d,u)
        pill(d,970,324,'Android',MINT,'#143c3e')
        pill(d,974,660,'GPS',MINT,'#143c3e')
        pill(d,1636,483,'Pilot',MINT,'#143c3e')
        bullets(d,['Use existing Android devices','Begin with a manageable pilot','Expand route by route'])
    elif kind in ['prepare','drive']:
        panel(d,'DRIVER WORKFLOW · ILLUSTRATIVE VIEW')
        phone(d,u,'prepare' if kind=='prepare' else 'drive')
        if kind=='drive':
            pill(d,955,337,'Live position',MINT,'#143c3e',20)
            pill(d,1636,622,'Direction',MINT,'#143c3e',20)
        else:
            bullets(d,['Bus number entered once per trip','Suggestions help reduce setup','Driver confirms Start trip'])
    elif kind=='operations':
        panel(d,'OPERATIONS MAP · ILLUSTRATIVE VIEW')
        map_art(d,(957,265,846,493),u)
        roundbox(d,(973,601,1300,737),'#f5f9fc',17)
        text(d,(992,618),'Bus B204',26,INK,True)
        text(d,(992,661),'12 · Central Station',23,INK)
        text(d,(992,697),'Fresh position',19,'#14786b')
        pill(d,1370,788,'Routes + stops + buses',MINT,'#153d3f',23)
    elif kind=='public':
        panel(d,'PASSENGER INFORMATION · ILLUSTRATIVE VIEW')
        roundbox(d,(956,268,1807,772),WHITE,24)
        text(d,(982,291),'Central Square',38,INK,True)
        text(d,(983,344),'Upcoming departures',23,'#59768a')
        text(d,(1630,301),'14:05',32,INK,True)
        rows=[('12','Central Station','14:08','LIVE ESTIMATE','Bus B204'),('5','Hospital','14:15','LIVE ESTIMATE','Bus B118'),('12','University','14:20','SCHEDULED','Timetable')]
        for i,(number,dest,clock,state,source) in enumerate(rows):
            yy=397+i*103
            if i: d.line((983,yy-15,1778,yy-15),fill='#d9e4eb',width=2)
            roundbox(d,(984,yy,1047,yy+55),'#176c60',11)
            text(d,(1000,yy+10),number,29,WHITE,True)
            text(d,(1065,yy),dest,29,INK,True)
            text(d,(1065,yy+40),source,21,'#627c8e')
            text(d,(1635,yy-2),clock,33,INK,True)
            text(d,(1565 if i<2 else 1605,yy+43),state,19,'#14786b' if i<2 else '#8a641f',True)
        text(d,(984,719),'Live estimates are labelled separately from the timetable.',22,'#527185')
        pill(d,965,794,'Information through a configured municipal dashboard',MINT,'#153d3f',22)
    elif kind=='manage':
        panel(d,'OPERATOR TOOLS · ILLUSTRATIVE VIEW')
        roundbox(d,(956,270,1808,787),WHITE,23)
        text(d,(984,296),'XACT Bus configuration',33,INK,True)
        for i,(name,selected) in enumerate([('Bus Stops',False),('Bus Routes',False),('Schedule',True),('Drivers',False)]):
            xx=984+i*204
            if selected: roundbox(d,(xx-9,356,xx+178,405),'#d8eee8',10)
            text(d,(xx,369),name,25,'#146a5e' if selected else '#637b8b',selected)
        text(d,(986,441),'Route 12 · Harbor',30,INK,True)
        for i,(tm,stop) in enumerate([('14:00','Harbor'),('14:08','Central Square'),('14:18','Central Station')]):
            yy=505+i*59
            text(d,(998,yy),tm,26,'#176c60',True)
            text(d,(1122,yy),stop,26,INK)
            d.line((988,yy+46,1765,yy+46),fill='#d8e4eb',width=1)
        pill(d,993,707,'GTFS import',WHITE,'#176c60',22)
        pill(d,1222,707,'Manual schedules',INK,'#e2ecef',22)
    elif kind=='resilience':
        panel(d,'CONNECTIVITY AND DATA QUALITY')
        labels=[('01','Connection drops','Phone retains reports'),('02','Reports queue','Original times preserved'),('03','Reconnect + retry','Reporting resumes')]
        for i,(num,label,detail) in enumerate(labels):
            yy=294+i*149
            roundbox(d,(960,yy,1804,yy+123),'#18374a',19)
            pill(d,981,yy+32,num,MINT,'#235349',24)
            text(d,(1082,yy+25),label,32,WHITE,True)
            text(d,(1083,yy+72),detail,24,MUTED)
        pill(d,970,773,'Stale feed: live estimate withdrawn',AMBER,'#493a2b',24)
    else:
        panel(d,'A PRACTICAL MUNICIPAL PILOT')
        map_art(d,(956,266,848,339),u,multiple=False)
        text(d,(982,651),'ONE ROUTE  /  REVIEW  /  EXPAND',30,MINT,True)
        text(d,(982,709),'Plan for devices, data, hosting,',28,WHITE)
        text(d,(982,753),'setup and support.',28,WHITE)
        pill(d,98,635,'Discuss a pilot for your municipality',MINT,'#153d3f',26)

def background():
    yy,xx=np.mgrid[0:H,0:W]
    a=np.exp(-(((xx-1640)/780)**2+((yy-330)/650)**2))
    b=np.exp(-(((xx-260)/650)**2+((yy-910)/450)**2))
    img=np.empty((H,W,3),dtype=np.uint8)
    for c,(base,glow,warm) in enumerate([(8,7,10),(26,17,4),(44,14,0)]):
        img[:,:,c]=np.clip(base+a*glow+b*warm,0,255).astype(np.uint8)
    return Image.fromarray(img)

BG = background()

def draw_frame(scene, local, duration, index, global_time, total):
    im=BG.copy()
    d=ImageDraw.Draw(im)
    u=max(0,min(1,local/duration))
    brand(d)
    text(d,(1290,66),'FOR MUNICIPALITIES & TRANSPORT OPERATORS',19,MUTED,True)
    text(d,(98,184),scene['chapter'],22,MINT,True)
    # A short, smooth title entrance; diagrams and vehicles keep moving.
    ease=1-(1-min(1,local/.65))**3
    offset=int(25*(1-ease))
    for i,line in enumerate(scene['title']):
        text(d,(94,255+i*106+offset),line,72,WHITE if i==0 else MINT,True)
    for i,line in enumerate(scene['body']):
        text(d,(99,505+i*49),line,29,MUTED)
    art(d,scene['kind'],u)
    # Always identify the visual's relationship to the actual app.
    text(d,(969,887),'ILLUSTRATIVE DISPLAYS AND SAMPLE DATA',18,MUTED)
    if scene['kind']=='cost':
        text(d,(99,829),'Deployment costs depend on local requirements.',21,MUTED)
    if scene['kind']=='close':
        text(d,(99,829),'A low-cost approach. Scope and costs agreed for each deployment.',21,MUTED)
    d.line((96,1033,1824,1033),fill='#2a4559',width=3)
    d.line((96,1033,96+1728*global_time/total,1033),fill=MINT,width=3)
    text(d,(99,1048),'XACT Bus  /  Customer overview',16,MUTED)
    text(d,(1745,1048),f'{index+1:02} / 09',16,MUTED)
    # Dip through the brand background between scenes without losing readability.
    opacity=min(1,local/.3,(duration-local)/.3)
    if opacity<1: im=Image.blend(BG,im,max(0,opacity))
    return im

def main():
    scenes=json.loads((ROOT/'storyboard.json').read_text())
    tracks=[]
    durations=[]
    for i,scene in enumerate(scenes):
        wav=ROOT/f'voice-{i:02}.wav'
        subprocess.run([FFMPEG,'-y','-loglevel','error','-i',str(ROOT/f'voice-{i:02}.mp3'),'-af',f'atempo={PACE}','-ar',str(SR),'-ac','1',str(wav)],check=True)
        with wave.open(str(wav)) as f:
            pcm=np.frombuffer(f.readframes(f.getnframes()),dtype=np.int16).astype(np.float32)/32768
        durations.append(math.ceil(max(8,len(pcm)/SR+1.35)*FPS)/FPS)
        tracks.append(pcm)
    total=sum(durations)
    print(f'Video length: {total:.2f}s; {W}x{H} at {FPS} fps',flush=True)
    n=round(total*SR)
    audio=np.zeros(n,dtype=np.float32)
    offset=0
    timeline=[]
    for scene,pcm,duration in zip(scenes,tracks,durations):
        start=round((offset+.35)*SR)
        audio[start:start+len(pcm)]+=pcm[:max(0,n-start)]*.93
        timeline.append({'start_seconds':offset,'duration_seconds':duration,**scene})
        offset+=duration
    # Original, restrained ambient bed: soft pads and a sparse mallet motif.
    t=np.arange(n,dtype=np.float32)/SR
    music=np.zeros(n,dtype=np.float32)
    chords=[[146.83,220,293.66],[130.81,196,261.63],[174.61,220,349.23],[164.81,246.94,329.63]]
    for beat in np.arange(0,total,6):
        lo=round(beat*SR); hi=min(n,lo+8*SR)
        tt=np.arange(hi-lo,dtype=np.float32)/SR
        env=np.minimum(1,tt/1.3)*np.minimum(1,(8-tt)/1.8)
        for frequency in chords[int(beat/6)%4]:
            music[lo:hi]+=.008*np.sin(2*np.pi*frequency*tt)*env
    for beat in np.arange(1.5,total,1.5):
        lo=round(beat*SR);hi=min(n,lo+2*SR)
        tt=np.arange(hi-lo,dtype=np.float32)/SR
        frequency=[587.33,440,523.25,659.25][int(beat/1.5)%4]
        music[lo:hi]+=.007*np.sin(2*np.pi*frequency*tt)*np.exp(-3*tt)*(1-np.exp(-60*tt))
    music*=np.minimum(1,t/2)*np.minimum(1,(total-t)/2)
    audio=np.clip(audio+music,-.99,.99)
    with wave.open(str(ROOT/'soundtrack.wav'),'wb') as f:
        f.setnchannels(1);f.setsampwidth(2);f.setframerate(SR)
        f.writeframes((audio*32767).astype(np.int16).tobytes())
    (ROOT/'timeline.json').write_text(json.dumps(timeline,indent=2))
    (ROOT/'narration.txt').write_text('\n\n'.join(s['voice'] for s in scenes))
    output=ROOT/'xact-bus-explainer-v2.mp4'
    log=(ROOT/'render.log').open('w')
    cmd=[FFMPEG,'-y','-loglevel','warning','-f','rawvideo','-vcodec','rawvideo','-pix_fmt','rgb24','-s',f'{W}x{H}','-r',str(FPS),'-i','-','-i',str(ROOT/'soundtrack.wav'),'-c:v','libx264','-preset','veryfast','-threads','4','-crf','20','-pix_fmt','yuv420p','-af','loudnorm=I=-16:TP=-1.5:LRA=11','-c:a','aac','-ar',str(SR),'-b:a','160k','-movflags','+faststart','-shortest',str(output)]
    encoder=subprocess.Popen(cmd,stdin=subprocess.PIPE,stderr=log)
    elapsed=0
    for index,(scene,duration) in enumerate(zip(scenes,durations)):
        count=round(duration*FPS)
        for frame in range(count):
            local=frame/FPS
            im=draw_frame(scene,local,duration,index,elapsed+local,total)
            if frame==count//2: im.save(ROOT/f'preview-{index:02}.png')
            if index==0 and frame==min(count-1,round(3*FPS)): im.save(ROOT/'poster.png')
            encoder.stdin.write(im.tobytes())
        print(f'Rendered scene {index+1}/{len(scenes)}: {scene["kind"]}',flush=True)
        elapsed+=duration
    encoder.stdin.close()
    if encoder.wait()!=0: raise RuntimeError((ROOT/'render.log').read_text())
    print(f'Created {output} ({output.stat().st_size/1e6:.1f} MB)',flush=True)

if __name__=='__main__':
    main()
