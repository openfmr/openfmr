# The engine is one program, so the image holds only that and the certificates it needs to
# reach login servers over HTTPS.
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd cmd
COPY internal internal
ARG TARGETOS TARGETARCH VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
	-ldflags "-s -w -X main.release=$VERSION" -o /openfmr ./cmd/openfmr

FROM scratch
LABEL org.opencontainers.image.source="https://github.com/openfmr/openfmr" org.opencontainers.image.licenses="Apache-2.0"
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /openfmr /openfmr
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/openfmr"]
CMD ["serve"]
