# Build outside the hook. The resulting image identity, not this recipe alone,
# must be reviewed and pinned in execution requirements.
FROM docker.io/library/golang:1.26.11-bookworm@sha256:ea47ee45f1284d60f9cc09cb2c3bb4f508c256b640bd8bb30342ff13d1adcb52

# The Go suite exercises Python reporting, shell/JQ actions and the npm wrapper.
# Record resolved distro versions; consumers pin the finished image identity.
# The base image trails Debian security updates (pam, zlib, libzstd, ...), so
# apply them before installing: the published image must not carry advisories
# whose fixes were already available when it was built.
RUN apt-get update && apt-get upgrade -y --no-install-recommends \
    && apt-get install -y --no-install-recommends python3 nodejs jq libnss-wrapper \
    && dpkg -L libnss-wrapper | awk '/\/libnss_wrapper.so$/ { print; exit }' > /opt/warden-nss-wrapper-path \
    && test -s /opt/warden-nss-wrapper-path \
    && dpkg-query -W > /opt/warden-distro-packages.txt \
    && rm -rf /var/lib/apt/lists/*

ENV GOTOOLCHAIN=local CGO_ENABLED=1 GOPATH=/opt/go GOMODCACHE=/opt/go/pkg/mod
ENV PATH=/opt/go/bin:/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
RUN go install go.klarlabs.de/coverctl@v1.20.0

WORKDIR /opt/warden-dependencies
COPY go.mod go.sum ./
RUN go mod download && go mod verify

COPY .github/warden/linux-test/run.sh /usr/local/bin/warden-linux-test
RUN chmod 0755 /usr/local/bin/warden-linux-test

ENV GOPROXY=off GOSUMDB=off GOFLAGS=-mod=readonly
WORKDIR /workspace
