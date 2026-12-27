FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=docker
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=$VERSION" -o /roost ./cmd/roost

FROM alpine:3
RUN apk add --no-cache ca-certificates ffmpeg && adduser -D -u 10001 roost && install -d -o roost /data
COPY --from=build /roost /usr/local/bin/roost
USER roost
ENV ROOST_DATA=/data ROOST_CONFIG=/data/config.yml
VOLUME /data
EXPOSE 8090
HEALTHCHECK CMD wget -qO- http://127.0.0.1:8090/healthz || exit 1
ENTRYPOINT ["roost"]
CMD ["serve"]
