package channel

import (
	"bufio"
	"bytes"
	"io"
	"strings"
)

// quadroSSE é um evento despachado pelo leitor.
type quadroSSE struct {
	ID    string
	Event string
	Data  string
}

// lerSSE lê o stream conforme o formato text/event-stream (linhas terminadas
// por \n, \r\n ou \r; comentários com ":"; data em várias linhas juntadas por
// \n) e chama aoQuadro a cada evento com dados. aoLer é chamado a cada linha,
// inclusive comentários, para o vigia de silêncio.
func lerSSE(r io.Reader, aoLer func(), aoQuadro func(quadroSSE) error) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	sc.Split(dividirLinhas)
	var (
		q       quadroSSE
		data    strings.Builder
		temData bool
	)
	for sc.Scan() {
		aoLer()
		linha := sc.Text()
		if linha == "" {
			if temData {
				q.Data = data.String()
				if err := aoQuadro(q); err != nil {
					return err
				}
			}
			q, temData = quadroSSE{}, false
			data.Reset()
			continue
		}
		if strings.HasPrefix(linha, ":") {
			continue
		}
		campo, valor, _ := strings.Cut(linha, ":")
		valor = strings.TrimPrefix(valor, " ")
		switch campo {
		case "id":
			q.ID = valor
		case "event":
			q.Event = valor
		case "data":
			if temData {
				data.WriteByte('\n')
			}
			data.WriteString(valor)
			temData = true
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}

// dividirLinhas separa por \n, \r\n ou \r.
func dividirLinhas(dados []byte, fim bool) (int, []byte, error) {
	if fim && len(dados) == 0 {
		return 0, nil, nil
	}
	if i := bytes.IndexAny(dados, "\r\n"); i >= 0 {
		if dados[i] == '\r' {
			if i+1 < len(dados) {
				if dados[i+1] == '\n' {
					return i + 2, dados[:i], nil
				}
				return i + 1, dados[:i], nil
			}
			if !fim {
				return 0, nil, nil // pode vir \n no próximo pedaço
			}
		}
		return i + 1, dados[:i], nil
	}
	if fim {
		return len(dados), dados, nil
	}
	return 0, nil, nil
}
