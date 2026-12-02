# KARINA core: policy engine + mandate/audit service, and the mock QRIS rail.
FROM golang:1.23-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/karina ./cmd/karina \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/mockqris ./cmd/mockqris \
 && mkdir -p /out/keys

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/karina /out/mockqris /
# Named volumes mounted at /keys inherit this ownership, so the nonroot user can write keys once.
COPY --from=build --chown=65532:65532 /out/keys /keys
USER 65532:65532
EXPOSE 8080 8090
ENTRYPOINT ["/karina"]
CMD ["serve"]
