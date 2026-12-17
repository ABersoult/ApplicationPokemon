# Étape 1 : compilation du serveur Go
FROM golang:1.25-alpine AS builder
WORKDIR /app

COPY main.go index.tmpl.html ./
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o quelpoke main.go

# Étape 2 : image d'exécution légère
FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app

COPY --from=builder /app/quelpoke ./quelpoke
COPY --chown=nonroot:nonroot photos/ ./photos/

ENV PORT=8082
EXPOSE 8082

CMD ["./quelpoke"]
