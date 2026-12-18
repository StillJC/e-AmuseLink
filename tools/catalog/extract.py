"""Development only: extract the factual catalog data of one GuitarFreaks/DrumMania disc.

Reads a disc image (a MAME CHD, unpacked to a temporary folder with MAME's chdman) and writes one JSON file with
what the catalog needs: the program's music table (song codes and the titles stored with them), its net_id list,
its course table, the titles of HDD songs, and where each was found. It reads the image only; the unpacked image is
deleted afterwards, and nothing of the disc but these facts and hashes is written. See README.md.

    python extract.py --chdman PATH/chdman.exe --chd PATH/gtfrk10m/d10jaa02.chd --out-dir extractions
"""
import argparse
import hashlib
import json
import os
import re
import shutil
import struct
import subprocess
import sys
import tempfile

SECTOR = 2048


def u16(d, o):
    return struct.unpack_from('<H', d, o)[0]


# Where a CHD header holds the SHA-1 of the uncompressed data and metadata (the identity MAME lists), by version.
CHD_SHA1_AT = {3: 80, 4: 48, 5: 84}


def chd_sha1(path):
    """The SHA-1 MAME identifies a CHD by, from its header."""
    with open(path, 'rb') as f:
        h = f.read(124)
    v = struct.unpack_from('>I', h, 12)[0] if len(h) >= 16 else 0
    if h[:8] != b'MComprHD' or v not in CHD_SHA1_AT:
        raise ValueError('%s is not a CHD of version 3 to 5' % os.path.basename(path))
    return h[CHD_SHA1_AT[v]:CHD_SHA1_AT[v] + 20].hex()


class Image:
    """Logical 2048-byte sectors of a CD image: MODE1/2352 raw sectors or plain 2048-byte ones."""

    def __init__(self, f, raw):
        self.f = f
        self.stride, self.skip = (2352, 16) if raw else (2048, 0)

    def read(self, lba, size):
        out = bytearray()
        for i in range((size + SECTOR - 1) // SECTOR):
            self.f.seek((lba + i) * self.stride + self.skip)
            out += self.f.read(SECTOR)
        return bytes(out[:size])


def iso_files(img):
    """Every file of the image's ISO 9660 file system: path -> (first sector, size)."""
    root = img.read(16, SECTOR)[156:190]
    files = {}

    def walk(lba, size, path):
        data, i = img.read(lba, size), 0
        while i < size:
            ln = data[i]
            if ln == 0:
                i = (i // SECTOR + 1) * SECTOR
                continue
            r = data[i:i + ln]
            i += ln
            name = r[33:33 + r[32]]
            if name in (b'\0', b'\1'):
                continue
            name = name.decode('latin1').split(';')[0]
            first, length = struct.unpack_from('<I', r, 2)[0], struct.unpack_from('<I', r, 10)[0]
            if r[25] & 2:
                walk(first, length, path + '/' + name)
            else:
                files[path + '/' + name] = (first, length)

    walk(struct.unpack_from('<I', root, 2)[0], struct.unpack_from('<I', root, 10)[0], '')
    return files


def flash_directory(d):
    """The largest table of (offset, size, type, hash) entries describing the files inside GAME.DAT."""
    best = None
    for o in range(0, min(0x400000, len(d)), 4):
        n = 0
        while o + 16 * (n + 1) <= len(d):
            off, size, typ, _ = struct.unpack_from('<4I', d, o + 16 * n)
            if off < len(d) and 0 < size < len(d) and off + size <= len(d) and typ < 16:
                n += 1
            else:
                break
        if n >= 30:
            offs = [struct.unpack_from('<I', d, o + 16 * i)[0] for i in range(n)]
            typs = {struct.unpack_from('<I', d, o + 16 * i + 8)[0] for i in range(n)}
            if len(set(offs)) == n and max(typs) < 8 and (best is None or n > best[1]):
                best = (o, n)
        if best and o > best[0] + best[1] * 16:
            break
    if best is None:
        raise ValueError('no file directory found in GAME.DAT')
    o, n = best
    return o, sorted(struct.unpack_from('<4I', d, o + 16 * i) for i in range(n))


def song_codes(paths):
    """Song codes named by the disc's chart files (A1234.FCN) and HDD song folders (DATA8/I1234/)."""
    codes = set()
    for p in paths:
        for m in re.findall(r'/[A-Z](\d{4})\.FCN$|/DATA8/I(\d{4})/', p):
            codes.update(int(x) for x in m if x)
    return codes


def music_table(d, ents, codes):
    """The music table: fixed-size records (92 or 80 bytes) whose song code appears twice, in ascending order."""
    for off, size, _, _ in ents:
        f = d[off:off + size]
        for rs in (92, 80):
            if size < rs * 50:
                continue
            for co in range(0, rs, 2):
                for dup in range(2, rs - co, 2):
                    c = []
                    while (len(c) + 1) * rs <= size:
                        v = u16(f, len(c) * rs + co)
                        if v == 0 or u16(f, len(c) * rs + co + dup) != v or (c and v <= c[-1]):
                            break
                        c.append(v)
                    if len(c) >= 50 and (len(set(c) & codes) > 40 if len(codes) > 40 else c[-1] < 4000):
                        return off, size, rs, co, c
    return None


def strings_at(g, o, n):
    """n NUL-terminated Shift-JIS strings starting at o, or None."""
    r = []
    for _ in range(n):
        e = g.find(b'\0', o)
        if e <= o or e - o > 64:
            return None
        try:
            t = g[o:e].decode('shift_jis')
        except UnicodeDecodeError:
            return None
        if any(ch < ' ' for ch in t):
            return None
        r.append(t)
        o = e + 1
    return r


def music_titles(d, ents, music):
    """The titles of the music table's songs and where they were found. Whole titles are stored as strings, after
    the table or in a file of their own; otherwise the record holds at most 15 characters at +0x4c."""
    off, size, rs, _, c = music
    f = d[off:off + size]
    tail = f[len(c) * rs:]
    for o in range(min(len(tail), 4096)):
        if (o == 0 or tail[o - 1] == 0) and tail[o] != 0:
            t = strings_at(tail, o, len(c))
            if t:
                return 'strings after table +%x' % (len(c) * rs + o), t
    for off2, size2, _, _ in ents:
        g = d[off2:off2 + size2]
        t = strings_at(g, 0, len(c))
        if t and len(g.rstrip(b'\0').split(b'\0')) == len(c):
            return 'string file @%x' % off2, t
    return 'record+0x4c (16 bytes)', [f[i * rs + 0x4c:i * rs + 0x5c].split(b'\0')[0].decode('shift_jis') for i in range(len(c))]


def net_id_list(d, ents, c):
    """The net_id list: a count, then that many ascending song codes from offset 24."""
    found = None
    for off, size, _, _ in ents:
        g = d[off:off + size]
        if size >= 24 and u16(g, 6) % 2 == 0 and 24 + u16(g, 6) <= size and u16(g, 6) // 2 == u16(g, 2):
            ls = [u16(g, 24 + 2 * i) for i in range(u16(g, 2))]
            if ls == sorted(ls) and (len(set(ls) & set(c)) > 40 if c else len(ls) >= 100 and len(set(ls)) == len(ls)):
                found = {'file_off': hex(off), 'version': g[1], 'codes': ls}
    return found


def course_table(d, ents, known):
    """The course table: a count, (offset, length) pairs from 0x10, and records of four song codes, six levels and
    two length-prefixed Shift-JIS strings (name and key)."""
    found = None
    for off, size, _, _ in ents:
        g = d[off:off + size]
        try:
            n = u16(g, 0)
            base = 0x10 + 8 * n
            if not 1 <= n <= 64 or base > size:
                continue
            cs = []
            for i in range(n):
                ro, rl = struct.unpack_from('<II', g, 0x10 + 8 * i)
                r = g[base + ro:base + ro + rl]
                l1, l2 = r[15], r[16]
                cs.append({'crsid': i, 'codes': list(struct.unpack_from('<4H', r, 0)), 'levels': list(r[8:14]),
                           'name': r[17:17 + l1].decode('shift_jis'), 'key': r[17 + l1:17 + l1 + l2].decode('shift_jis')})
        except (struct.error, IndexError, UnicodeDecodeError):
            continue
        if all(set(x['codes']) <= known and x['name'] for x in cs):
            found = {'file_off': hex(off), 'list': cs}
    return found


def parse_game_dat(d, paths):
    """The catalog facts of one program (GAME.DAT), given the paths of the disc's files."""
    out = {'game_dat_sha256': hashlib.sha256(d).hexdigest()}
    o, ents = flash_directory(d)
    out['flash_dir'] = [hex(o), len(ents)]
    music = music_table(d, ents, song_codes(paths))
    if music is None:
        out['title_kind'] = None
        c = []
    else:
        off, _, rs, co, c = music
        out['title_kind'], titles = music_titles(d, ents, music)
        out['music'] = {'file_off': hex(off), 'record': rs, 'code_at': co,
                        'rows': [{'idx': i, 'code': v, 'title': t} for i, (v, t) in enumerate(zip(c, titles))]}
    n = net_id_list(d, ents, c)
    if n:
        out['net_id'] = n
    cs = course_table(d, ents, set(c) | set(n['codes'] if n else []))
    if cs:
        out['courses'] = cs
    return out


def extract(img, tag, chd_name, set_name, sha1):
    """Everything the catalog needs from one disc image."""
    files = iso_files(img)
    out = {'tag': tag, 'set': set_name, 'chd': chd_name, 'chd_sha1': sha1, 'files': len(files)}
    if '/GAME.DAT' in files:
        out.update(parse_game_dat(img.read(*files['/GAME.DAT']), files))
    mi = sorted(p for p in files if re.search(r'/MI\d{4}\.BIN$', p))
    if mi:
        out['hdd_mi'] = []
        for p in mi:
            b = img.read(*files[p])
            out['hdd_mi'].append({'code': u16(b, 0), 'title': b[0x4c:0x5c].split(b'\0')[0].decode('shift_jis')})
    if '/HD_DATA.BIN' in files:
        b = img.read(*files['/HD_DATA.BIN'])
        out['hd_data'] = list(struct.unpack_from('<%dH' % (len(b) // 2), b))
    out['disc_net_id_files'] = [p for p in files if p.lower().endswith('net_id.bin')]
    return out


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n\n')[0])
    ap.add_argument('--chdman', required=True, help="MAME's chdman")
    ap.add_argument('--chd', required=True, help='the disc image; its folder name is taken as the MAME set')
    ap.add_argument('--out-dir', required=True, help='where <disc>.json is written')
    ap.add_argument('--work-dir', help='where the image is unpacked for a moment (default: a temporary folder)')
    a = ap.parse_args(argv)
    tag = os.path.splitext(os.path.basename(a.chd))[0]
    sha1 = chd_sha1(a.chd)
    work = tempfile.mkdtemp(prefix='catalog-', dir=a.work_dir)
    try:
        cue, binf = os.path.join(work, tag + '.cue'), os.path.join(work, tag + '.bin')
        subprocess.run([a.chdman, 'extractcd', '-i', a.chd, '-o', cue, '-ob', binf], capture_output=True, check=True)
        with open(cue) as f:
            raw = 'MODE1/2352' in f.read()
        with open(binf, 'rb') as f:
            out = extract(Image(f, raw), tag, os.path.basename(a.chd),
                          os.path.basename(os.path.dirname(os.path.abspath(a.chd))), sha1)
    finally:
        shutil.rmtree(work, ignore_errors=True)
    os.makedirs(a.out_dir, exist_ok=True)
    with open(os.path.join(a.out_dir, tag + '.json'), 'w', encoding='utf-8', newline='\n') as f:
        json.dump(out, f, ensure_ascii=False, indent=0)
        f.write('\n')
    print(tag, 'music', len(out.get('music', {}).get('rows', [])), out.get('title_kind'),
          'net_id', len(out.get('net_id', {}).get('codes', [])), 'courses', len(out.get('courses', {}).get('list', [])),
          'hdd', len(out.get('hdd_mi', [])))


if __name__ == '__main__':
    sys.exit(main())
