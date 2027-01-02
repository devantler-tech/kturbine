# The engine and the programs it calls. Build it with image/build.sh.
FROM golang:1.27.5@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags=-s -o /kturbine .

FROM alpine:3.23@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2
# Alpine keeps only the newest version of a package, so a pinned one would soon break the build.
# hadolint ignore=DL3018
RUN n=0; until apk add --no-cache bash ca-certificates curl gawk git github-cli jq; do \
      n=$((n + 1)); [ "$n" -lt 5 ] || exit 1; sleep $((n * 5)); \
    done
# The claim and text scripts, at one reviewed commit. A new commit needs new checksums.
WORKDIR /scripts
COPY image/scripts.sha256 ./
ARG SOURCE=https://raw.githubusercontent.com/devantler-tech/monorepo/4381491a38806b19f29f19adfb3f8efb47c882b1
RUN for f in LICENSE.md .claude/scripts/agent-claim.sh .claude/scripts/pr-body-contract.sh \
      .claude/scripts/markdown-structural-lines.awk .claude/scripts/pr-body-public-tlds.txt; do \
      curl -fsSO --retry 5 --retry-all-errors --connect-timeout 10 --max-time 60 "$SOURCE/$f" || exit 1; \
    done && sha256sum -c scripts.sha256 && chmod 0755 ./*.sh
COPY LICENSE /licenses/kturbine
COPY --from=build /usr/local/go/LICENSE /licenses/go
COPY --from=build /kturbine /usr/local/bin/kturbine
COPY testdata/before.json testdata/after.json /usr/local/share/kturbine/examples/
WORKDIR /
USER 65532:65532
# The engine runs as a Job and ends by itself.
HEALTHCHECK NONE
ENTRYPOINT ["kturbine"]
