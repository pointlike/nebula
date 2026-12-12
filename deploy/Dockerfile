# Build context: a verified Linux release directory (see RELEASE.md).
FROM debian:trixie-slim
RUN install -d -m 0700 -o 10001 -g 10001 /cache /state
COPY --chmod=0555 nebula /usr/local/bin/nebula
USER 10001:10001
ENTRYPOINT ["/usr/local/bin/nebula"]
