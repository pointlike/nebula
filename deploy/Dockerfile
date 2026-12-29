# Build context: a verified Linux release directory (see RELEASE.md).
FROM debian:trixie-slim
RUN install -d -m 0700 -o 10001 -g 10001 /cache /state
COPY --chmod=0555 nebula /usr/local/bin/nebula
COPY --chmod=0444 LICENSE THIRD_PARTY_NOTICES.txt /usr/share/doc/nebula/
USER 10001:10001
ENTRYPOINT ["/usr/local/bin/nebula"]
