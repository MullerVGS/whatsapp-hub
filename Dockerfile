# Binário único, estático (driver SQLite em Go puro, sem CGO).
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG REVISION=desconhecida
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.revisao=${REVISION}" -o /out/whatsapp-hub ./cmd/whatsapp-hub

FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata \
 && adduser -D -H -u 10001 hub \
 && mkdir /data /backups /run/transcritor && chown hub:hub /data /backups /run/transcritor
COPY --from=build /out/whatsapp-hub /usr/local/bin/whatsapp-hub
ENV TZ=America/Sao_Paulo ADDR=:8000 DATA_DIR=/data BACKUP_DIR=/backups
USER hub
VOLUME /data
EXPOSE 8000
HEALTHCHECK --interval=30s --timeout=5s --retries=3 CMD wget -q -O /dev/null http://127.0.0.1:8000/saude || exit 1
ENTRYPOINT ["whatsapp-hub"]
CMD ["serve"]
