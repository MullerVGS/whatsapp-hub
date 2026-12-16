package arquivos

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"math/rand/v2"
)

// analisarOgg tira a duração de um Ogg Opus (pela granule position da última
// página, menos o pre-skip do OpusHead) e gera a onda que a nota de voz mostra. Porte do bridge
// do fork.
func analisarOgg(dados []byte) (segundos uint32, onda []byte, err error) {
	if len(dados) < 4 || string(dados[:4]) != "OggS" {
		return 0, nil, errors.New("não é Ogg")
	}
	var ultimaGranule uint64
	// A granule position do Opus conta sempre a 48 kHz; a taxa do OpusHead é
	// só a da gravação original.
	const taxa = 48000
	var preSkip uint16
	achouHead := false
	for i := 0; i < len(dados); {
		if i+27 >= len(dados) {
			break
		}
		if string(dados[i:i+4]) != "OggS" {
			i++
			continue
		}
		granule := binary.LittleEndian.Uint64(dados[i+6 : i+14])
		seq := binary.LittleEndian.Uint32(dados[i+18 : i+22])
		nSeg := int(dados[i+26])
		if i+27+nSeg >= len(dados) {
			break
		}
		tamPagina := 27 + nSeg
		for _, t := range dados[i+27 : i+27+nSeg] {
			tamPagina += int(t)
		}
		if !achouHead && seq <= 1 {
			pagina := dados[i:min(i+tamPagina, len(dados))]
			// OpusHead: versão (1), canais (1), pre-skip (2), taxa original (4)…
			if p := bytes.Index(pagina, []byte("OpusHead")); p >= 0 && p+8+8 <= len(pagina) {
				preSkip = binary.LittleEndian.Uint16(pagina[p+10 : p+12])
				achouHead = true
			}
		}
		if granule != 0 && granule != math.MaxUint64 {
			ultimaGranule = granule
		}
		i += tamPagina
	}
	if !achouHead {
		return 0, nil, errors.New("sem OpusHead: não é Ogg Opus")
	}
	if ultimaGranule > uint64(preSkip) {
		segundos = uint32(math.Ceil(float64(ultimaGranule-uint64(preSkip)) / float64(taxa)))
	} else {
		segundos = uint32(len(dados) / 2000)
	}
	segundos = min(max(segundos, 1), 300)
	return segundos, ondaSintetica(segundos), nil
}

// ondaSintetica gera os 64 valores (0–100) da onda da nota de voz, estáveis
// para a mesma duração.
func ondaSintetica(segundos uint32) []byte {
	const n = 64
	onda := make([]byte, n)
	r := rand.New(rand.NewPCG(uint64(segundos), 0x6f6e6461))
	freq := float64(min(int(segundos), 120)) / 30.0
	for i := range onda {
		pos := float64(i) / n
		v := 35*math.Sin(pos*math.Pi*freq*8) + 17.5*math.Sin(pos*math.Pi*freq*16)
		v += (r.Float64() - 0.5) * 15
		v = v*(0.7+0.3*math.Sin(pos*math.Pi)) + 50
		onda[i] = byte(min(max(v, 0), 100))
	}
	return onda
}
