"""Pack w2c2's active data segments as a ROMFS image for the original 3DS."""
from pathlib import Path
import re
import sys

root = Path(sys.argv[1])
source = root / 'link.c'
text = source.read_text()
data_path = root / 'm4_link.data'
if not data_path.is_file():
    generated = ', '.join(p.name for p in sorted(root.glob('*.data'))) or 'none'
    sys.exit(f'Expected {data_path} (module basename must be link.wasm); generated data files: {generated}')
data = data_path.read_bytes()
romfs = root / 'romfs'
romfs.mkdir(exist_ok=True)
segments = re.findall(r'm4_linkData(\d+)=m4_linkData\+(\d+);\nLOAD_DATA\(\(\*i->m0\), (\d+)U, m4_linkData\1, (\d+)\);', text)
assert segments and len(segments) == text.count('LOAD_DATA(')
with (romfs / 'initial.bin').open('wb') as f:
    for _, pos, dest, length in segments:
        pos,dest,length=map(int,(pos,dest,length))
        assert pos+length<=len(data)
        f.seek(dest)
        f.write(data[pos:pos+length])
text = re.sub(r'static void m4_linkInitDataSegments\(m4_linkInstance\* i\) \{.*?\n\}', 'static void m4_linkInitDataSegments(m4_linkInstance* i) { link_load(i->m0); }', text, flags=re.S)
text=re.sub(r'^const U8\* m4_linkData\d+;\n','',text,flags=re.M)
text,n=re.subn(r'wasmMemoryAllocate\((\d+), 65536, false\)',r'link_memory(\1)',text)
assert n==1
entries=re.findall(r'wasmTableSet\(&i->t0,offset\+(\d+),\(wasmFunc\)&(f\d+),&i->common\);',text)
assert entries and all(int(idx)==i for i,(idx,_) in enumerate(entries))
table='static const wasmFunc functions[] = {'+','.join('(wasmFunc)&'+name for _,name in entries)+'};\nfor (unsigned n=0;n<sizeof(functions)/sizeof(*functions);++n) wasmTableSet(&i->t0, offset+n,functions[n],&i->common);'
text=re.sub(r'(wasmTableSet\(&i->t0,offset\+\d+,\(wasmFunc\)&f\d+,&i->common\);\n)+',table+'\n',text)
source.write_text(text)
header=root/'link.h'
header.write_text(re.sub(r'^extern const U8\* m4_linkData\d+;\n','',header.read_text(),flags=re.M).replace('#include "w2c2_base.h"','#include "w2c2_base.h"\nwasmMemory *link_memory(U32 pages);\nvoid link_load(wasmMemory *m);\nU32 link_grow(wasmMemory *m,U32 delta);'))
# link_grow never moves data. Only scalar loads/stores can use the fixed
# base pointer; size checks and memory.grow must still see the live memory.
access = re.compile(r'\b([if](?:32|64)_(?:load|store)\w*\()i->m0,')
instance = 'm4_linkInstance* i = (m4_linkInstance*)instance;'
for unit in root.glob('m4_link.s*.c'):
    body = unit.read_text().replace('wasmMemoryGrow(', 'link_grow(')
    if access.search(body):
        assert instance in body
        body = body.replace(instance, instance + '\nwasmMemory local_mem = {.data=i->m0->data};')
        body = access.sub(r'\1&local_mem,', body)
    unit.write_text(body)
