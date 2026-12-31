#!/usr/bin/env python3
"""Gera emojis.zip a partir da fonte Noto Color Emoji (bitmaps de 136x128).

Uso: python3 gerar.py /usr/share/fonts/truetype/noto/NotoColorEmoji.ttf
Precisa de fonttools e Pillow com WebP.

Cada entrada se chama pelos códigos do emoji em hexadecimal, separados por
hífen, sem o seletor de variação (FE0F) e sem os tons de pele: icone.go reduz
o emoji pedido à mesma forma.
"""
import io
import pathlib
import sys
import zipfile
from concurrent.futures import ProcessPoolExecutor

from fontTools.ttLib import TTFont
from PIL import Image

FE0F = 0xFE0F
TONS = range(0x1F3FB, 0x1F400)
REGIONAIS = range(0x1F1E6, 0x1F200)
GENEROS = (0x2640, 0x2642)
PRIVADOS = 0xE0000



def sequencias(fonte):
    """Leva cada sequência de códigos ao glifo dela."""
    glifo_para_codigo, seqs = {}, {}
    for codigo, glifo in fonte.getBestCmap().items():
        glifo_para_codigo.setdefault(glifo, codigo)
        if 0xA0 < codigo < PRIVADOS and codigo not in REGIONAIS and codigo not in TONS:
            seqs[(codigo,)] = glifo
    for tabela in fonte["GSUB"].table.LookupList.Lookup[0].SubTable:
        for primeiro, ligaduras in tabela.ligatures.items():
            for lig in ligaduras:
                seq = [glifo_para_codigo.get(g) for g in [primeiro, *lig.Component]]
                if None in seq or any(c in TONS for c in seq):
                    continue
                # A fonte repete as sequências de gênero de trás para a frente.
                if seq[0] in GENEROS and len(seq) > 1:
                    continue
                seqs[tuple(c for c in seq if c != FE0F)] = lig.LigGlyph
    return seqs


def comprimir(item):
    nome, png = item
    img = Image.open(io.BytesIO(png)).convert("RGBA")
    if img.getbbox() is None:
        return nome, None
    saida = io.BytesIO()
    img.save(saida, "WEBP", quality=80, method=4)
    return nome, saida.getvalue()


def main():
    fonte = TTFont(sys.argv[1])
    bitmaps = fonte["CBDT"].strikeData[0]
    itens = []
    for seq, glifo in sorted(sequencias(fonte).items()):
        png = getattr(bitmaps.get(glifo), "imageData", None)
        if png:
            itens.append(("-".join(f"{c:x}" for c in seq), png))
    destino = pathlib.Path(__file__).with_name("emojis.zip")
    total = 0
    with ProcessPoolExecutor(8) as pool, zipfile.ZipFile(destino, "w", zipfile.ZIP_STORED) as z:
        for nome, dados in pool.map(comprimir, itens, chunksize=32):
            if dados:
                z.writestr(zipfile.ZipInfo(nome, (2026, 1, 1, 0, 0, 0)), dados)
                total += 1
    print(total, "emojis,", destino.stat().st_size, "bytes")


if __name__ == "__main__":
    main()
