# The upstream collector binary predates Go's eMudhra fix. Supply the verified
# CA bundle independently until upstream ships a patched Go build.
# See docs/runbooks/emudhra-ca-update.md.
FROM gcr.io/distroless/static-debian13:nonroot@sha256:516757106de35205efb70b91ba03f6f1298424a0678c603255cf2852a7000087 AS certificates

FROM otel/opentelemetry-collector-contrib:0.166.0@sha256:3e18fe04181de50bdd72e23ad4a4d6214b54351e63d496f1c58127cc4541ad7f

COPY --from=certificates /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt

COPY config.yaml /etc/otelcol-contrib/config.yaml
