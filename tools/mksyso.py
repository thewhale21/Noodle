#!/usr/bin/env python3
"""Make a Go-linkable COFF resource object (.syso) holding an application icon.

usage: mksyso.py icon.ico out_windows_amd64.syso [amd64|arm64]

The Go linker merges a .syso's .rsrc section into the exe, so Explorer, the taskbar and
Apps & features show the icon. Layout: root -> {RT_ICON, RT_GROUP_ICON} -> id -> language -> data entry.
"""
import struct, sys

def main(ico_path, out_path, arch="amd64"):
    ico = open(ico_path, "rb").read()
    reserved, typ, count = struct.unpack_from("<HHH", ico, 0)
    assert typ == 1 and count > 0, "not an .ico"
    images, group_entries = [], []
    for i in range(count):
        w, h, cc, res, planes, bits, size, off = struct.unpack_from("<BBBBHHII", ico, 6 + 16 * i)
        images.append(ico[off:off + size])
        group_entries.append(struct.pack("<BBBBHHIH", w, h, cc, res, planes, bits, size, i + 1))
    group = struct.pack("<HHH", 0, 1, count) + b"".join(group_entries)

    LANG = 0x0409
    n = count
    # directory sizes
    root_size = 16 + 8 * 2
    icon_dir_size = 16 + 8 * n
    grp_dir_size = 16 + 8
    lang_size = 16 + 8
    root_off = 0
    icon_dir_off = root_off + root_size
    grp_dir_off = icon_dir_off + icon_dir_size
    lang_off = grp_dir_off + grp_dir_size                 # n icon lang dirs, then 1 group lang dir
    entries_off = lang_off + lang_size * (n + 1)
    blobs_off = entries_off + 16 * (n + 1)
    blobs_off = (blobs_off + 3) & ~3

    blobs = images + [group]
    blob_offsets, cur = [], blobs_off
    for b in blobs:
        blob_offsets.append(cur)
        cur = (cur + len(b) + 3) & ~3
    total = cur

    buf = bytearray(total)
    def dir_header(at, named, ids):
        struct.pack_into("<IIHHHH", buf, at, 0, 0, 0, 0, named, ids)
    SUB = 0x80000000
    # root: RT_ICON (3) then RT_GROUP_ICON (14), ascending
    dir_header(root_off, 0, 2)
    struct.pack_into("<II", buf, root_off + 16, 3, SUB | icon_dir_off)
    struct.pack_into("<II", buf, root_off + 24, 14, SUB | grp_dir_off)
    # RT_ICON: ids 1..n -> language dirs
    dir_header(icon_dir_off, 0, n)
    for i in range(n):
        struct.pack_into("<II", buf, icon_dir_off + 16 + 8 * i, i + 1, SUB | (lang_off + lang_size * i))
    # RT_GROUP_ICON: id 1 -> language dir
    dir_header(grp_dir_off, 0, 1)
    struct.pack_into("<II", buf, grp_dir_off + 16, 1, SUB | (lang_off + lang_size * n))
    # language dirs -> data entries
    relocs = []
    for i in range(n + 1):
        at = lang_off + lang_size * i
        dir_header(at, 0, 1)
        struct.pack_into("<II", buf, at + 16, LANG, entries_off + 16 * i)
        e = entries_off + 16 * i
        struct.pack_into("<IIII", buf, e, blob_offsets[i], len(blobs[i]), 0, 0)
        relocs.append(e)  # OffsetToData is an RVA: relocate it against the section
        buf[blob_offsets[i]:blob_offsets[i] + len(blobs[i])] = blobs[i]

    machine = {"amd64": 0x8664, "arm64": 0xAA64}[arch]
    reloc_type = {"amd64": 3, "arm64": 2}[arch]  # IMAGE_REL_AMD64_ADDR32NB / IMAGE_REL_ARM64_ADDR32NB
    nrel = len(relocs)
    raw_ptr = 20 + 40
    rel_ptr = raw_ptr + len(buf)
    sym_ptr = rel_ptr + 10 * nrel
    out = bytearray()
    out += struct.pack("<HHIIIHH", machine, 1, 0, sym_ptr, 1, 0, 0)
    out += struct.pack("<8sIIIIIIHHI", b".rsrc", 0, 0, len(buf), raw_ptr, rel_ptr, 0, nrel, 0, 0xC0000040)
    out += buf
    for r in relocs:
        out += struct.pack("<IIH", r, 0, reloc_type)   # symbol 0 = the .rsrc section symbol
    out += struct.pack("<8sIhHBB", b".rsrc", 0, 1, 0, 3, 0)  # name, value, section 1, type 0, STATIC, no aux
    out += struct.pack("<I", 4)                              # empty string table
    open(out_path, "wb").write(out)
    print(f"{out_path}: {count} icon sizes, {len(out)} bytes")

if __name__ == "__main__":
    main(*sys.argv[1:])
