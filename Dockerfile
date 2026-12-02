# syntax=docker/dockerfile:1
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/commute ./cmd/commute

# No config, addresses or keys in the image: everything is set in the web UI and stored in /data.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/commute /commute
VOLUME /data
ENV COMMUTE_DB=/data/commute.db COMMUTE_LISTEN=:8080
EXPOSE 8080
USER nonroot:nonroot
ENTRYPOINT ["/commute"]
CMD ["serve"]
