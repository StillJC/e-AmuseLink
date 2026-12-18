"""Tests of the catalog tools, on synthetic data only: no game file is needed or used.

    python -m unittest discover -s tools/catalog
"""
import io
import json
import os
import struct
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import assemble  # noqa: E402
import extract  # noqa: E402


# A synthetic ISO 9660 image.

def dir_record(name, lba, size, is_dir):
    n = name.encode('latin1')
    ln = 33 + len(n) + (len(n) + 1) % 2
    r = bytearray(ln)
    r[0] = ln
    struct.pack_into('<I', r, 2, lba)
    struct.pack_into('>I', r, 6, lba)
    struct.pack_into('<I', r, 10, size)
    struct.pack_into('>I', r, 14, size)
    r[25] = 2 if is_dir else 0
    r[32] = len(n)
    r[33:33 + len(n)] = n
    return bytes(r)


def iso(files):
    """A 2048-byte-sector image holding files {"/DIR/NAME": bytes}, one directory level deep at most."""
    sectors = {}
    nxt = [20]

    def alloc(data):
        lba = nxt[0]
        nxt[0] += max(1, (len(data) + 2047) // 2048)
        sectors[lba] = data
        return lba

    tree = {}
    for path, data in files.items():
        parts = path.strip('/').split('/')
        tree.setdefault(parts[0] if len(parts) == 2 else '', {})[parts[-1]] = data
    root_entries = []
    for d, entries in sorted(tree.items()):
        recs = [dir_record('\0', 0, 2048, True), dir_record('\1', 0, 2048, True)]
        for name, data in sorted(entries.items()):
            recs.append(dir_record(name + ';1', alloc(data), len(data), False))
        if d == '':
            root_entries += recs[2:]
        else:
            root_entries.append(dir_record(d, alloc(b''.join(recs)), 2048, True))
    root = b''.join([dir_record('\0', 0, 2048, True), dir_record('\1', 0, 2048, True)] + root_entries)
    root_lba = alloc(root)
    pvd = bytearray(2048)
    pvd[0:6] = b'\x01CD001'
    pvd[156:190] = dir_record('\0', root_lba, 2048, True)
    sectors[16] = bytes(pvd)
    img = bytearray(2048 * nxt[0])
    for lba, data in sectors.items():
        img[lba * 2048:lba * 2048 + len(data)] = data
    return bytes(img)


def raw2352(img):
    """The same image as MODE1/2352 raw sectors: 16 bytes of header and 288 of error correction around each."""
    return b''.join(b'\xff' * 16 + img[i:i + 2048] + b'\xee' * 288 for i in range(0, len(img), 2048))


# A synthetic GAME.DAT.

CODES = list(range(100, 160))  # 60 songs


def game_dat(whole_titles=True, net_ids=None, courses=None):
    files = []
    rs = 92
    table = bytearray(rs * len(CODES))
    for i, c in enumerate(CODES):
        struct.pack_into('<HH', table, i * rs, c, c)
        table[i * rs + 0x4c:i * rs + 0x5c] = ('Song number %04d' % c).encode()[:15].ljust(16, b'\0')
    if whole_titles:
        table += b''.join(('Song number %04d, whole' % c).encode() + b'\0' for c in CODES)
    files.append(bytes(table))
    ids = CODES if net_ids is None else net_ids
    nid = bytearray(24 + 2 * len(ids))
    nid[1] = 3
    struct.pack_into('<HxxH', nid, 2, len(ids), 2 * len(ids))
    struct.pack_into('<%dH' % len(ids), nid, 24, *ids)
    files.append(bytes(nid))
    if courses:
        recs = []
        for name, codes in courses:
            r = bytearray(17)
            struct.pack_into('<4H', r, 0, *codes)
            r[8:14] = bytes([1, 2, 3, 4, 5, 6])
            n, k = name.encode('shift_jis'), b'KEY'
            r[15], r[16] = len(n), len(k)
            recs.append(bytes(r) + n + k)
        head = bytearray(0x10 + 8 * len(recs))
        struct.pack_into('<H', head, 0, len(recs))
        o = 0
        for i, r in enumerate(recs):
            struct.pack_into('<II', head, 0x10 + 8 * i, o, len(r))
            o += len(r)
        files.append(bytes(head) + b''.join(recs))
    while len(files) < 32:
        files.append(b'\x01' * 64)
    directory_at = 0x100
    d = bytearray(directory_at + 16 * len(files) + 16)
    for i, f in enumerate(files):
        off = len(d)
        d += f + b'\0' * (-len(f) % 4)
        struct.pack_into('<4I', d, directory_at + 16 * i, off, len(f), 1, 0)
    return bytes(d)


class ExtractTest(unittest.TestCase):
    def test_reads_both_sector_layouts(self):
        files = {'/GAME.DAT': b'program', '/DATA/A0123.FCN': b'chart', '/DATA8/MI0123.BIN': b'x' * 3000}
        img = iso(files)
        for raw, data in ((False, img), (True, raw2352(img))):
            image = extract.Image(io.BytesIO(data), raw)
            got = extract.iso_files(image)
            self.assertEqual(sorted(got), sorted(files))
            for p, content in files.items():
                self.assertEqual(image.read(*got[p]), content)

    def test_song_codes(self):
        self.assertEqual(extract.song_codes(['/DATA/A0123.FCN', '/DATA8/I0456/X.BIN', '/OTHER/A0789.BIN']), {123, 456})

    def test_whole_titles_net_id_and_courses(self):
        d = game_dat(courses=[('COURSE A', [100, 101, 102, 103]), ('COURSE B', [104, 105, 106, 107])])
        out = extract.parse_game_dat(d, [])
        self.assertEqual(out['flash_dir'], ['0x100', 32])
        self.assertTrue(out['title_kind'].startswith('strings after table'))
        rows = out['music']['rows']
        self.assertEqual([r['code'] for r in rows], CODES)
        self.assertEqual(rows[5], {'idx': 5, 'code': 105, 'title': 'Song number 0105, whole'})
        self.assertEqual((out['music']['record'], out['music']['code_at']), (92, 0))
        self.assertEqual(out['net_id']['codes'], CODES)
        self.assertEqual(out['net_id']['version'], 3)
        self.assertEqual([c['name'] for c in out['courses']['list']], ['COURSE A', 'COURSE B'])
        self.assertEqual(out['courses']['list'][1]['codes'], [104, 105, 106, 107])

    def test_titles_from_records(self):
        out = extract.parse_game_dat(game_dat(whole_titles=False), [])
        self.assertEqual(out['title_kind'], 'record+0x4c (16 bytes)')
        self.assertEqual(out['music']['rows'][0]['title'], 'Song number 010')
        self.assertNotIn('courses', out)

    def test_course_with_unknown_song_is_not_a_course_table(self):
        out = extract.parse_game_dat(game_dat(courses=[('COURSE A', [100, 101, 102, 9999])]), [])
        self.assertNotIn('courses', out)

    def test_no_file_directory(self):
        with self.assertRaises(ValueError):
            extract.parse_game_dat(b'\0' * 4096, [])

    def test_chd_identity(self):
        with tempfile.TemporaryDirectory() as tmp:
            p = os.path.join(tmp, 'x.chd')
            for version, at in extract.CHD_SHA1_AT.items():
                h = bytearray(124)
                h[:8] = b'MComprHD'
                struct.pack_into('>I', h, 12, version)
                h[at:at + 20] = bytes(range(20))
                with open(p, 'wb') as f:
                    f.write(h)
                self.assertEqual(extract.chd_sha1(p), bytes(range(20)).hex())
            with open(p, 'wb') as f:
                f.write(b'not a chd')
            with self.assertRaises(ValueError):
                extract.chd_sha1(p)


# Synthetic extractions for the assembler.

def disc(tag, rows=None, whole=True, net_ids=None, courses=None, mi=None):
    j = {'tag': tag, 'set': 'set' + tag[:3], 'chd': tag + '.chd', 'chd_sha1': '00' * 20, 'files': 3}
    if rows is not None:
        j.update(game_dat_sha256='11' * 32, flash_dir=['0x100', 32],
                 title_kind='strings after table +0' if whole else 'record+0x4c (16 bytes)',
                 music={'file_off': '0x200', 'record': 92, 'code_at': 0,
                        'rows': [{'idx': i, 'code': c, 'title': t} for i, (c, t) in enumerate(rows)]})
    if net_ids is not None:
        j['net_id'] = {'file_off': '0x300', 'version': 1, 'codes': net_ids}
    if courses is not None:
        j['courses'] = {'file_off': '0x400', 'list': [{'crsid': i, 'codes': c, 'levels': [], 'name': n, 'key': 'K'}
                                                       for i, (n, c) in enumerate(courses)]}
    if mi is not None:
        j['hdd_mi'] = [{'code': c, 'title': t} for c, t in mi]
    return j


def fixture():
    long9 = 'A Long Title For Nine'  # whole in GF9; GF10 stores 15 characters of it
    programs = {'gf8dm7': ['g8', 'd7'], 'gf8dm7puv': ['g8p', 'd7p'], 'gf9dm8': ['g9', 'd8'],
                'gf10dm9': ['d10a', 'd09a'], 'gf11dm10': ['d39a', 'd40a']}
    old = [(1, 'One'), (2, 'Two')]
    ext = {
        'g8': disc('g8', old), 'd7': disc('d7', old),
        'g8p': disc('g8p', old + [(3, 'Three')]), 'd7p': disc('d7p', old + [(4, 'Four')]),
        'g9': disc('g9', old + [(5, long9), (6, 'Six whole title here')]),
        'd8': disc('d8', old + [(5, long9), (7, 'Seven')]),
        'd10a': disc('d10a', [(1, 'One'), (5, long9[:15]), (8, 'Eight is exactl')], whole=False, net_ids=[1, 5, 6, 8]),
        'd09a': disc('d09a', [(1, 'One'), (5, long9[:15]), (8, 'Eight is exactl')], whole=False, net_ids=[1, 5, 6, 8]),
        'd39a': disc('d39a', [(1, 'One'), (9, 'Nine')], whole=False, net_ids=[1, 9, 10], courses=[('C1', [1, 9, 1, 9]), ('C2', [1, 10, 1, 1])]),
        'd40a': disc('d40a', [(1, 'One'), (9, 'Nine')], whole=False, net_ids=[1, 9, 10], courses=[('C1', [1, 9, 1, 9]), ('C2', [1, 10, 1, 1])]),
        'd39hdd': disc('d39hdd', mi=[(10, 'Ten')]),
    }
    updates = {'D10': {'version': [1, 6], 'song_ids': [1, 5, 6, 8, 20, 21]}, 'D09': {'version': [1, 6], 'song_ids': [1, 5, 6, 8, 20, 21]},
               'D39': {'version': [2, 2], 'song_ids': [1, 9, 10]}, 'D40': {'version': [2, 2], 'song_ids': [1, 9, 10]}}
    return ext, updates, programs


class AssembleTest(unittest.TestCase):
    def build(self, ext=None):
        e, updates, programs = fixture()
        saved = assemble.TITLE_DISCS
        assemble.TITLE_DISCS = dict(programs, gf10dm9=('d10', 'd09'), gf11dm10=('d39', 'd40'))
        try:
            cat = assemble.Catalog(ext or e, updates, programs)
            return cat, cat.build(4)
        finally:
            assemble.TITLE_DISCS = saved

    def song(self, data, fam, code):
        return next(((s['title'], s['complete']) for s in data['songs'] if s['family'] == fam and s['code'] == code), None)

    def numbers(self, data, fam, kind):
        return next(n for n in data['numbers'] if n['family'] == fam and n['kind'] == kind)

    def test_title_rules(self):
        cat, data = self.build()
        # A cut title completed by the unique whole title with that prefix.
        self.assertEqual(self.song(data, 'gf10dm9', 5), ('A Long Title For Nine', True))
        self.assertIn('completed from gf9dm8', cat.prov['gf10dm9'][5][0])
        # A 15-character title nothing completes stays possibly cut.
        self.assertEqual(self.song(data, 'gf10dm9', 8), ('Eight is exactl', False))
        # A shorter one is whole.
        self.assertEqual(self.song(data, 'gf11dm10', 9), ('Nine', True))
        # A song the family has no title for borrows the nearest older family's whole title.
        self.assertEqual(self.song(data, 'gf10dm9', 6), ('Six whole title here', True))
        self.assertIn('borrowed from gf9dm8', cat.prov['gf10dm9'][6][0])
        # HDD song files give titles.
        self.assertEqual(self.song(data, 'gf11dm10', 10), ('Ten', True))
        self.assertEqual(cat.prov['gf11dm10'][10][1], ['d39hdd'])

    def test_numbers(self):
        _, data = self.build()
        self.assertEqual(self.numbers(data, 'gf8dm7', 'musicid')['map'], [[1, 1], [2, 2]])
        # Positions where the guitar and drum programs disagree are not mapped.
        self.assertEqual(self.numbers(data, 'gf8dm7puv', 'musicnum')['map'], [[0, 1], [1, 2]])
        self.assertEqual(self.numbers(data, 'gf9dm8', 'music_num')['map'], [[0, 1], [1, 2], [2, 5]])
        # netid: only the prefix every net_id list shares; the rest is ambiguous.
        n10 = self.numbers(data, 'gf10dm9', 'netid')
        self.assertEqual(n10['map'], [[0, 1], [1, 5], [2, 6], [3, 8]])
        self.assertEqual(n10['ambiguous'], [[4, 5]])
        n11 = self.numbers(data, 'gf11dm10', 'netid')
        self.assertNotIn('ambiguous', n11)
        self.assertEqual(n11['map'], [[0, 1], [1, 9], [2, 10]])
        self.assertEqual(data['courses'][1], {'family': 'gf11dm10', 'number': 1, 'name': 'C2', 'songs': [1, 10, 1, 1]})

    def test_disagreeing_titles(self):
        # Guitar and drum titles that disagree are not used: the older generation's whole title is, where there is
        # one; otherwise the song has no title and its number is not mapped.
        ext, _, _ = fixture()
        ext['d09a'] = disc('d09a', [(1, 'One'), (5, 'Something else'), (8, 'Eight differs!!')], whole=False, net_ids=[1, 5, 6, 8])
        cat, data = self.build(ext)
        self.assertEqual(self.song(data, 'gf10dm9', 5), ('A Long Title For Nine', True))
        self.assertIn('borrowed from gf9dm8', cat.prov['gf10dm9'][5][0])
        self.assertIsNone(self.song(data, 'gf10dm9', 8))
        self.assertNotIn([3, 8], self.numbers(data, 'gf10dm9', 'netid')['map'])
        self.assertEqual([c for c, _ in cat.report['gf10dm9 conflicting cut titles']], [5, 8])

    def test_output_is_deterministic(self):
        cat, data = self.build()
        text = assemble.render(data)
        again_cat, again = self.build()
        self.assertEqual(text, assemble.render(again))
        self.assertEqual(cat.provenance(), again_cat.provenance())
        self.assertEqual(json.loads(text), data)
        self.assertIn('{"family": "gf10dm9", "kind": "netid", "ambiguous": [[4, 5]], "map": [\n', text)
        self.assertTrue(text.endswith('\n}\n'))
        ext, updates, _ = fixture()
        raw = {'updates_work/%s/net_id.json' % k: json.dumps(v).encode() for k, v in updates.items()}
        self.assertEqual(assemble.sources(ext, raw), assemble.sources(dict(reversed(list(ext.items()))), raw))

    def test_nested_net_id_lists_required(self):
        ext, updates, programs = fixture()
        updates['D10']['song_ids'] = [1, 6, 5]
        with self.assertRaises(SystemExit):
            assemble.Catalog(ext, updates, programs).build(1)


if __name__ == '__main__':
    unittest.main()
