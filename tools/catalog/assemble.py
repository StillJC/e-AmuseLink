"""Development only: assemble internal/catalog/catalog.json from per-disc extractions (extract.py).

Also writes provenance.tsv (where every title came from and how it was completed) and sources.json (the discs and
lists used, with their hashes and where in each program the data was found). The same inputs always give the same
three files, byte for byte. See README.md for the rules.

    python assemble.py --extractions DIR --updates ../../updates_work --version 1 \\
        --out ../../internal/catalog/catalog.json --provenance provenance.tsv --sources sources.json
"""
import argparse
import collections
import glob
import hashlib
import json
import os
import sys

ORDER = ['gf8dm7', 'gf8dm7puv', 'gf9dm8', 'gf10dm9', 'gf11dm10']  # oldest first

# The discs holding each family's program (GAME.DAT), every revision: a number is named only where all agree.
PROGRAMS = {
    'gf8dm7': ['c08jaa02', 'c07jaa02'],
    'gf8dm7puv': ['c08jba02', 'c07jca02'],
    'gf9dm8': ['c39jaa02', 'c38jaa02'],
    'gf10dm9': ['d10jaa02', 'd10jab01', 'd10jba02', 'd09jaa02', 'd09jab01'],
    'gf11dm10': ['d39jaa02', 'd40jaa02'],
}
# The discs a family's titles are taken from: its program discs, and for GF10 to GF11 every disc of the game,
# HDD song discs included.
TITLE_DISCS = {'gf8dm7': PROGRAMS['gf8dm7'], 'gf8dm7puv': PROGRAMS['gf8dm7puv'], 'gf9dm8': PROGRAMS['gf9dm8'],
               'gf10dm9': ('d10', 'd09'), 'gf11dm10': ('d39', 'd40')}
# eamold's latest ee'mall net_id lists, per family.
UPDATES = {'gf10dm9': ('D10', 'D09'), 'gf11dm10': ('D39', 'D40')}
FIELD = 15  # bytes of a title GF10 to GF11 keep


def title_discs(fam, tags):
    sel = TITLE_DISCS[fam]
    return [t for t in sorted(tags) if (t in sel if isinstance(sel, list) else t.startswith(sel))]


def sjis_len(t):
    return len(t.encode('shift_jis', 'replace'))


class Catalog:
    def __init__(self, ext, updates, programs=PROGRAMS):
        self.ext, self.updates, self.programs = ext, updates, programs
        self.report = collections.defaultdict(list)
        self.songs = {f: {} for f in ORDER}      # family -> code -> (title, complete)
        self.prov = {f: {} for f in ORDER}       # family -> code -> (method, sources)
        self.numbers, self.courses = [], []

    # Titles.

    def own_titles(self):
        """Each family's own titles: whole ones (stored as strings) and ones from fixed 16-byte fields."""
        self.full_src = {f: collections.defaultdict(lambda: collections.defaultdict(set)) for f in ORDER}
        self.part_src = {f: collections.defaultdict(lambda: collections.defaultdict(set)) for f in ORDER}
        for fam in ORDER:
            for tag in title_discs(fam, self.ext):
                j = self.ext[tag]
                whole = (j.get('title_kind') or '').startswith('string')
                for r in (j.get('music') or {}).get('rows', []):
                    (self.full_src if whole else self.part_src)[fam][r['code']][r['title'].strip()].add(tag)
                for m in j.get('hdd_mi') or []:
                    self.part_src[fam][m['code']][m['title'].strip()].add(tag)
        self.fulls = {f: {c: next(iter(v)) for c, v in self.full_src[f].items() if len(v) == 1} for f in ORDER}

    def resolve_titles(self):
        for fam in ORDER:
            full, part = self.full_src[fam], self.part_src[fam]
            for code in sorted(set(full) | set(part)):
                c, p = set(full.get(code, {})), set(part.get(code, {}))
                if len(c) > 1:
                    self.report[fam + ' conflicting own titles'].append((code, sorted(c)))
                    continue
                if c:
                    t = next(iter(c))
                    if any(not t.startswith(x) for x in p):
                        self.report[fam + ' cut title disagrees with own whole title'].append((code, t, sorted(p)))
                        continue
                    self.set_title(fam, code, t, True, 'own whole title', full[code][t])
                    continue
                longest = max(p, key=len)
                if any(not longest.startswith(x) for x in p):
                    self.report[fam + ' conflicting cut titles'].append((code, sorted(p)))
                    continue
                src = set().union(*part[code].values())
                if sjis_len(longest) < FIELD:
                    self.set_title(fam, code, longest, True, 'own title, shorter than the field', src)
                    continue
                donors = sorted(o for o in ORDER if o != fam and code in self.fulls[o] and self.fulls[o][code].startswith(longest))
                cands = {self.fulls[o][code] for o in donors}
                if len(cands) == 1:
                    self.set_title(fam, code, cands.pop(), True, 'own %d-character title completed from %s' % (FIELD, '+'.join(donors)), src)
                else:
                    if len(cands) > 1:
                        self.report[fam + ' several completions'].append((code, sorted(cands)))
                    self.set_title(fam, code, longest, False, 'own %d-character title, possibly cut short' % FIELD, src)

    def set_title(self, fam, code, title, complete, method, sources):
        self.songs[fam][code] = (title, complete)
        self.prov[fam][code] = (method, sorted(sources))

    def has_title(self, fam, code):
        """Whether the family has a title for the code: its own, else the nearest older family's whole title."""
        if code in self.songs[fam]:
            return True
        for o in reversed(ORDER[:ORDER.index(fam)]):
            if code in self.fulls[o]:
                self.set_title(fam, code, self.fulls[o][code], True, 'whole title borrowed from ' + o,
                               self.full_src[o][code][self.fulls[o][code]])
                return True
        return False

    # Numbers.

    def music(self, tag):
        j = self.ext.get(tag)
        return [r['code'] for r in j['music']['rows']] if j and j.get('music') else None

    def agree(self, lists, what):
        """Positions on which every list names the same code."""
        out = {}
        for i in range(max(len(x) for x in lists)):
            vals = {x[i] if i < len(x) else None for x in lists}
            if len(vals) == 1 and None not in vals:
                out[i] = vals.pop()
            else:
                self.report[what + ' disagreeing positions'].append(i)
        return out

    def add(self, fam, kind, mapping, ambiguous=None):
        m = sorted((k, v) for k, v in mapping.items() if self.has_title(fam, v))
        missing = sorted(v for v in mapping.values() if not self.has_title(fam, v))
        if missing:
            self.report['%s %s: codes without a title' % (fam, kind)] = missing
        n = {'family': fam, 'kind': kind}
        if ambiguous:
            n['ambiguous'] = ambiguous
        n['map'] = [list(x) for x in m]
        self.numbers.append(n)

    def program_lists(self, fam):
        lists = [self.music(t) for t in self.programs[fam]]
        if any(x is None for x in lists):
            raise SystemExit('%s: missing extractions of %s' % (fam, self.programs[fam]))
        return lists

    def map_numbers(self):
        for fam in ('gf8dm7', 'gf8dm7puv'):
            lists = self.program_lists(fam)
            self.add(fam, 'musicid', {c: c for c in set().union(*map(set, lists))})
            if fam == 'gf8dm7puv':
                self.add(fam, 'musicnum', self.agree(lists, fam + ' musicnum'))
        self.add('gf9dm8', 'music_num', self.agree(self.program_lists('gf9dm8'), 'gf9dm8 music_num'))
        # netid is a position in the net_id list the cabinet holds: the program's, or a longer one installed by an
        # ee'mall download (eamold's lists are the latest; earlier downloads are not known). The lists are sorted and
        # each contains the one before, so a position means the same song in every list only within their shared
        # prefix; positions beyond it are ambiguous.
        for fam in ('gf10dm9', 'gf11dm10'):
            lists = [self.ext[t]['net_id']['codes'] for t in self.programs[fam]]
            lists += [self.updates[g]['song_ids'] for g in UPDATES[fam]]
            for x in lists:
                if x != sorted(x) or not (set(lists[0]) <= set(x) or set(x) <= set(lists[0])):
                    raise SystemExit(fam + ': net_id lists are not nested')
            n = 0
            while all(n < len(x) for x in lists) and len({x[n] for x in lists}) == 1:
                n += 1
            last = max(map(len, lists)) - 1
            self.add(fam, 'netid', {i: lists[0][i] for i in range(n)}, [[n, last]] if last >= n else None)

    def map_courses(self):
        cl = [self.ext[t]['courses']['list'] for t in self.programs['gf11dm10']]
        for i in range(max(map(len, cl))):
            vals = {json.dumps((x[i]['name'], x[i]['codes'])) if i < len(x) else None for x in cl}
            if len(vals) != 1 or None in vals:
                self.report['gf11dm10 course disagreeing'].append(i)
                continue
            name, codes = json.loads(vals.pop())
            if not all(self.has_title('gf11dm10', c) for c in codes):
                self.report['gf11dm10 course with a song without a title (its songs are left out)'].append(i)
                codes = []
            self.courses.append({'family': 'gf11dm10', 'number': i, 'name': name, 'songs': codes})

    def build(self, version):
        self.own_titles()
        self.resolve_titles()
        self.map_numbers()
        self.map_courses()
        return {'data_version': version,
                'songs': [{'family': f, 'code': c, 'title': t, 'complete': k}
                          for f in ORDER for c, (t, k) in sorted(self.songs[f].items())],
                'numbers': self.numbers, 'courses': self.courses}

    def provenance(self):
        lines = ['family\tcode\tcomplete\tmethod\tdiscs']
        for f in ORDER:
            for c in sorted(self.songs[f]):
                method, src = self.prov[f][c]
                lines.append('%s\t%d\t%s\t%s\t%s' % (f, c, 'yes' if self.songs[f][c][1] else 'no', method, ','.join(src)))
        return '\n'.join(lines) + '\n'


def render(data):
    """catalog.json: one record per line, so that changes are easy to review."""
    D = lambda o: json.dumps(o, ensure_ascii=False, separators=(', ', ': '))
    songs, numbers, courses = data['songs'], data['numbers'], data['courses']
    comma = lambda i, xs: ',' if i < len(xs) - 1 else ''
    lines = ['{', '"data_version": %d,' % data['data_version'], '"songs": [']
    lines += [D(x) + comma(i, songs) for i, x in enumerate(songs)]
    lines += ['],', '"numbers": [']
    for i, n in enumerate(numbers):
        head = '{"family": %s, "kind": %s, ' % (D(n['family']), D(n['kind']))
        if n.get('ambiguous'):
            head += '"ambiguous": %s, ' % D(n['ambiguous'])
        lines.append(head + '"map": [')
        m = n['map']
        lines += [', '.join(D(x) for x in m[k:k + 8]) + (',' if k + 8 < len(m) else '') for k in range(0, len(m), 8)]
        lines.append(']}' + comma(i, numbers))
    lines += ['],', '"courses": [']
    lines += [D(x) + comma(i, courses) for i, x in enumerate(courses)]
    lines += [']', '}']
    return '\n'.join(lines) + '\n'


def sources(ext, update_files):
    """The discs and lists used, with their identities and where each fact was found in them."""
    discs = []
    for tag in sorted(ext):
        j = ext[tag]
        e = {'disc': tag, 'set': j.get('set'), 'chd_sha1': j.get('chd_sha1'), 'files': j.get('files')}
        if j.get('game_dat_sha256'):
            e['game_dat_sha256'] = j['game_dat_sha256']
            e['file_directory'] = j['flash_dir'][0]
        if j.get('music'):
            m = j['music']
            e['music_table'] = {'offset': m['file_off'], 'record_bytes': m['record'], 'code_at': m['code_at'],
                                'songs': len(m['rows']), 'titles': j['title_kind']}
        if j.get('net_id'):
            e['net_id'] = {'offset': j['net_id']['file_off'], 'version': j['net_id']['version'], 'songs': len(j['net_id']['codes'])}
        if j.get('courses'):
            e['courses'] = {'offset': j['courses']['file_off'], 'count': len(j['courses']['list'])}
        if j.get('hdd_mi'):
            e['hdd_song_files'] = len(j['hdd_mi'])
        discs.append(e)
    lists = [{'file': name, 'sha256': hashlib.sha256(raw).hexdigest(), 'version': json.loads(raw)['version'],
              'songs': len(json.loads(raw)['song_ids'])} for name, raw in sorted(update_files.items())]
    return json.dumps({'discs': discs, 'net_id_lists': lists}, ensure_ascii=False, indent=1) + '\n'


def load(extractions, updates_dir):
    ext = {}
    for p in sorted(glob.glob(os.path.join(extractions, '*.json'))):
        with open(p, encoding='utf-8') as f:
            ext[os.path.basename(p)[:-5]] = json.load(f)
    raw = {}
    for g in sorted({g for gs in UPDATES.values() for g in gs}):
        with open(os.path.join(updates_dir, g, 'net_id.json'), 'rb') as f:
            raw['updates_work/%s/net_id.json' % g] = f.read()
    return ext, raw


def write(path, text):
    with open(path, 'w', encoding='utf-8', newline='\n') as f:
        f.write(text)


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n\n')[0])
    ap.add_argument('--extractions', required=True, help="folder of extract.py's <disc>.json files")
    ap.add_argument('--updates', required=True, help="eamold's updates_work folder (D09, D10, D39, D40)")
    ap.add_argument('--version', type=int, required=True, help='the catalog data version')
    ap.add_argument('--out', required=True)
    ap.add_argument('--provenance', required=True)
    ap.add_argument('--sources', required=True)
    a = ap.parse_args(argv)
    ext, raw = load(a.extractions, a.updates)
    cat = Catalog(ext, {k.split('/')[1]: json.loads(v) for k, v in raw.items()})
    data = cat.build(a.version)
    write(a.out, render(data))
    write(a.provenance, cat.provenance())
    write(a.sources, sources(ext, raw))
    for f in ORDER:
        print(f, 'titles', len(cat.songs[f]), 'possibly cut', sum(not k for _, k in cat.songs[f].values()))
    print('methods', dict(sorted(collections.Counter(m.split(' from ')[0] for f in ORDER for m, _ in cat.prov[f].values()).items())))
    for n in data['numbers']:
        print(n['family'], n['kind'], len(n['map']), 'ambiguous', n.get('ambiguous'))
    print('courses', len(data['courses']))
    for k, v in cat.report.items():
        print('REPORT', k, v if len(str(v)) < 300 else str(v)[:300] + '...')


if __name__ == '__main__':
    sys.exit(main())
