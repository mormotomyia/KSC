FROM golang:1.22 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /ksc ./cmd/ksc

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /ksc /ksc
ENTRYPOINT ["/ksc"]
CMD ["-config", "/etc/ksc/ksc.yaml", "-interval", "15m"]
