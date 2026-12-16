import re,sys,datetime
# --refresh-unpublished is for the release train after it verifies that the
# target tag is absent locally and at the publishing authority.
if len(sys.argv) not in (2, 3) or (len(sys.argv) == 3 and sys.argv[2] != '--refresh-unpublished'):
    sys.exit('usage: release-prep-changelog.py VERSION [--refresh-unpublished]')
ver=sys.argv[1]
refresh=len(sys.argv)==3
s=open('CHANGELOG.md').read()
# Split into sections at "## [" headings. EVERY "## [Unreleased]" block is unreleased
# work (hand-edited branches and union merges leave several); the old code cut only the
# first, so the rest were never released in the notes. Cut them all, leave one empty block.
parts=re.split(r'(?m)^(?=## \[)',s)
preamble=parts[0]; secs=parts[1:]
unrel=[p for p in secs if p.startswith('## [Unreleased]')]
versioned=[p for p in secs if not p.startswith('## [Unreleased]')]
heading=re.compile(r'^## \['+re.escape(ver)+r'\](?=\s|$)')
matching=[i for i,section in enumerate(versioned) if heading.match(section)]
if matching and (not refresh or matching != [0]):
    sys.exit('existing version requires an explicit refresh of the latest unpublished release')
released='\n'.join(versioned)
def bullets(b):
    out=[];cur=[];plain=False
    for line in b.split('\n'):
        if line.startswith('- '):
            if cur: out.append('\n'.join(cur))
            cur=[line];plain=False
        elif line.startswith('#'):
            if cur: out.append('\n'.join(cur)); cur=[]
            plain=False
        elif not line.strip():
            if plain and cur:
                out.append('\n'.join(cur));cur=[];plain=False
            elif cur:
                cur.append(line)
        elif cur and line.startswith('Refs:'):
            cur.append('  '+line)
        elif cur and line.startswith('  '):
            cur.append(line)
        elif plain:
            cur.append('  '+line)
        else:
            if cur: out.append('\n'.join(cur))
            cur=['- '+line];plain=True
    if cur: out.append('\n'.join(cur))
    return [b.rstrip() for b in out]
def normalized(b):
    return re.sub(r'\W+',' ',b).strip().lower()
released_keys={normalized(b) for b in bullets(released)}
new=[];seen=set()
for blk in unrel:
    for b in bullets(blk):
        key=normalized(b)
        if key and key not in seen and key not in released_keys:
            seen.add(key); new.append(b)
assert new, "no new bullets"
# Prepare both outputs before writing: a missing or ambiguous canon section must
# not leave the main changelog partially updated.
p='docs/stacklab/pantheon-pt/canon/CHANGELOG.md'; t=open(p).read()
titles=[(re.search(r'\*\*(.+?)\*\*',b).group(1) if re.search(r'\*\*(.+?)\*\*',b) else b[2:].strip()) for b in new]
m=re.search(r'^## ',t,re.M); assert m, "no heading in canon changelog"
if matching:
    canon_heading=re.compile(r'^## [^\n]*\bv'+re.escape(ver)+r' release candidate[ \t]*$',re.M)
    canon_matches=list(canon_heading.finditer(t))
    if len(canon_matches)!=1 or canon_matches[0].start()!=m.start():
        sys.exit('existing release has no unique latest canon release candidate')
    versioned[0]=versioned[0].rstrip('\n')+'\n\n'+'\n\n'.join(new)+'\n\n'
    following=re.search(r'^## ',t[canon_matches[0].end():],re.M)
    end=canon_matches[0].end()+following.start() if following else len(t)
    canon=t[:end].rstrip('\n')+'\n'+'\n'.join('- '+x for x in titles)+'\n\n'+t[end:]
    changelog=preamble+'## [Unreleased]\n\n'+''.join(versioned)
else:
    sec='## [%s] — %s\n\n%s\n'%(ver,datetime.date.today().isoformat(),'\n\n'.join(new))
    changelog=preamble+'## [Unreleased]\n\n'+sec+'\n'+''.join(versioned)
    add='## %s — v%s release candidate\n\n%s\n\n'%(datetime.date.today().isoformat(),ver,'\n'.join('- '+x for x in titles))
    canon=t[:m.start()]+add+t[m.start():]
open('CHANGELOG.md','w').write(changelog)
open('VERSION','w').write(ver+'\n')
open(p,'w').write(canon)
print(len(new),"bullets")
