# syntax=docker/dockerfile:1.7@sha256:a57df69d0ea827fb7266491f2813635de6f17269be881f696fbfdf2d83dda33e

FROM golang:1.25.12-alpine3.24@sha256:56961d79ea8129efddcc0b8643fd8a5416b4e6228cfd477e3fd61deb2672c587 AS build
WORKDIR /src

COPY go.mod go.sum ./
# go.mod carries `replace fiatjaf.com/nostr => ./third_party/fiatjaf.com/nostr`,
# so the replacement tree has to exist before the module graph can be resolved --
# `go mod download` fails outright without it. It is copied separately, and
# before the rest of the source, to keep the dependency layer cacheable: the fork
# changes about as rarely as go.mod does.
# See docs/designs/gonostr-subscription-race.md.
COPY third_party ./third_party
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build \
    -mod=readonly \
    -trimpath \
    -buildvcs=false \
    -ldflags="-s -w -buildid=" \
    -o /out/manifest ./cmd/manifest
# The Beads compatibility shell ships in the image for local and CI use. The
# image entry point stays `manifest`; naming approval for distributing `bd` is
# tracked in docs/legal/bd-binary-name-review.md and gates release packaging,
# not this build.
RUN CGO_ENABLED=0 GOOS=linux go build \
    -mod=readonly \
    -trimpath \
    -buildvcs=false \
    -ldflags="-s -w -buildid=" \
    -o /out/bd ./cmd/bd

# The release runs the suite in this stage and reads its verdict from
# /report (scripts/hive-release.sh): exit is the suite's exit code, summary
# its pass=, fail= and skip= counts, failures what failed. A failing suite
# does not fail this stage, so the report can always be copied out; the
# release script is what refuses to go on.
FROM build AS test
# A CI checkout is readable by its owner only and COPY keeps modes, so the
# user the suite runs as is given the stage's own copy of the source.
# bash runs the release-gate script that cmd/bd tests.
RUN apk add --no-cache bash git python3 && adduser -D -u 10001 tester && \
    mkdir /report && chown -R tester /report /src
USER tester
ENV GOCACHE=/tmp/go-build GOFLAGS=-buildvcs=false GOPROXY=off
# This stage has no browser, on purpose: the one test that drives a browser
# and a CLI together is run by make check, which a change passes before it is
# submitted.
ENV MANIFEST_CONVERGENCE_BROWSER=skip
RUN (CGO_ENABLED=0 go test -count=1 -json ./... > /report/tests.json; echo $? > /report/exit) && \
    python3 scripts/go-test-report.py /report/tests.json /report && rm -rf "$GOCACHE"

FROM alpine:3.22.5@sha256:14358309a308569c32bdc37e2e0e9694be33a9d99e68afb0f5ff33cc1f695dce
# The revision label ties the image to its commit. A build that does not say
# which commit it is says so.
ARG GIT_COMMIT=unknown
LABEL org.opencontainers.image.revision="${GIT_COMMIT}"
RUN addgroup -S -g 65532 manifest \
    && adduser -S -D -H -u 65532 -G manifest manifest \
    && install -d -m 0700 -o manifest -g manifest /tmp/manifest /var/lib/manifest
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/manifest /usr/local/bin/manifest
COPY --from=build /out/bd /usr/local/bin/bd
RUN ln -s manifest /usr/local/bin/nostrig
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/manifest"]
CMD ["serve", "--observability-addr", "127.0.0.1:8080", "--outbox-path", "/var/lib/manifest/outbox.json", "--instance-lock", "/var/lib/manifest/instance.lock"]
