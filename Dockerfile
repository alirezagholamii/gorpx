FROM golang:1.27.4-bookworm AS build
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd/ ./cmd/
COPY internal/ ./internal/
RUN CGO_ENABLED=0 go build -trimpath -o /out/gorpx ./cmd/gorpx

FROM gcr.io/distroless/static-debian13:nonroot
WORKDIR /app

COPY --from=build /out/gorpx /usr/local/bin/gorpx
COPY LICENSE /usr/share/licenses/gorpx/LICENSE

EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/gorpx"]
CMD ["-config", "/app/gorpx.yaml"]
