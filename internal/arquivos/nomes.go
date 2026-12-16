package arquivos

import (
	"bytes"
	"mime"
	"path/filepath"
	"strings"
	"unicode"
)

// NomeSeguro deixa só o nome do arquivo: sem pasta, sem caracteres de
// controle, sem começar com ponto e com até 200 caracteres.
func NomeSeguro(nome string) string {
	nome = strings.ReplaceAll(nome, "\\", "/")
	if i := strings.LastIndex(nome, "/"); i >= 0 {
		nome = nome[i+1:]
	}
	nome = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, nome)
	nome = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(nome), "."))
	if r := []rune(nome); len(r) > 200 {
		nome = string(r[:200])
	}
	return nome
}

// tiposPorExtensao vem antes do mime.TypeByExtension, que depende dos
// arquivos de tipos da máquina.
var tiposPorExtensao = map[string]string{
	".pdf": "application/pdf", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png",
	".gif": "image/gif", ".webp": "image/webp", ".heic": "image/heic", ".mp4": "video/mp4",
	".mov": "video/quicktime", ".3gp": "video/3gpp", ".ogg": "audio/ogg", ".opus": "audio/ogg",
	".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".aac": "audio/aac", ".wav": "audio/wav",
	".txt": "text/plain", ".csv": "text/csv", ".json": "application/json", ".zip": "application/zip",
	".doc": "application/msword", ".xls": "application/vnd.ms-excel", ".ppt": "application/vnd.ms-powerpoint",
	".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	".odt":  "application/vnd.oasis.opendocument.text", ".ods": "application/vnd.oasis.opendocument.spreadsheet",
}

var extensoesPorTipo = map[string]string{
	"application/pdf": ".pdf", "image/jpeg": ".jpg", "image/png": ".png", "image/gif": ".gif",
	"image/webp": ".webp", "video/mp4": ".mp4", "video/quicktime": ".mov", "audio/ogg": ".ogg",
	"audio/mpeg": ".mp3", "audio/mp4": ".m4a", "audio/aac": ".aac", "audio/wav": ".wav",
	"text/plain": ".txt", "text/csv": ".csv", "application/json": ".json", "application/zip": ".zip",
}

// assinaturas reconhecem o tipo pelo começo do arquivo quando o nome não diz.
var assinaturas = []struct {
	inicio []byte
	tipo   string
}{
	{[]byte("%PDF-"), "application/pdf"},
	{[]byte("\x89PNG\r\n\x1a\n"), "image/png"},
	{[]byte("\xff\xd8\xff"), "image/jpeg"},
	{[]byte("GIF8"), "image/gif"},
	{[]byte("OggS"), "audio/ogg"},
	{[]byte("PK\x03\x04"), "application/zip"},
}

// Octeto é o tipo de um arquivo que não se reconhece.
const Octeto = "application/octet-stream"

// MimeDe decide o tipo pela extensão do nome e, sem ela, pelo conteúdo.
func MimeDe(nome string, inicio []byte) string {
	ext := strings.ToLower(filepath.Ext(nome))
	if t, ok := tiposPorExtensao[ext]; ok {
		return t
	}
	if ext != "" {
		if t := mime.TypeByExtension(ext); t != "" {
			return strings.TrimSpace(strings.SplitN(t, ";", 2)[0])
		}
	}
	for _, a := range assinaturas {
		if bytes.HasPrefix(inicio, a.inicio) {
			return a.tipo
		}
	}
	if len(inicio) >= 12 && string(inicio[:4]) == "RIFF" && string(inicio[8:12]) == "WEBP" {
		return "image/webp"
	}
	return Octeto
}

// tipoBase tira os parâmetros ("audio/ogg; codecs=opus" → "audio/ogg").
func tipoBase(t string) string {
	return strings.ToLower(strings.TrimSpace(strings.SplitN(t, ";", 2)[0]))
}

// ExtensaoDe devolve a extensão de um tipo ("" se não souber).
func ExtensaoDe(tipo string) string {
	t := tipoBase(tipo)
	if e, ok := extensoesPorTipo[t]; ok {
		return e
	}
	if l, _ := mime.ExtensionsByType(t); len(l) > 0 {
		return l[0]
	}
	return ""
}

// completarExtensao põe a extensão do tipo num nome que não tem nenhuma.
func completarExtensao(nome, tipo string) string {
	if filepath.Ext(nome) != "" || tipo == Octeto {
		return nome
	}
	return nome + ExtensaoDe(tipo)
}

// NomeDaMidia é o nome do arquivo de uma mídia recebida: o do documento ou,
// sem nome (foto, vídeo, áudio, figurinha), o tipo com a extensão.
func NomeDaMidia(tipo, arquivo, mimetype string) string {
	if n := NomeSeguro(arquivo); n != "" {
		return n
	}
	if tipo == "" {
		tipo = "arquivo"
	}
	return completarExtensao(NomeSeguro(tipo), tipoBase(mimetype))
}
