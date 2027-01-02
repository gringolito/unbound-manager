FROM ubuntu:24.04 AS packaged

RUN apt-get update \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends unbound dns-root-data \
    && useradd --system --user-group --groups unbound unbound-manager \
    && install -o unbound -g unbound -m 644 /usr/share/dns/root.key /var/lib/unbound/root.key

FROM ubuntu:24.04 AS build

ARG UNBOUND_VERSION
RUN apt-get update \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
        bison build-essential flex gpg libevent-dev libexpat1-dev libssl-dev pkg-config
ADD https://nlnetlabs.nl/downloads/unbound/unbound-${UNBOUND_VERSION}.tar.gz /src/unbound.tar.gz
ADD https://nlnetlabs.nl/downloads/unbound/unbound-${UNBOUND_VERSION}.tar.gz.asc /src/unbound.tar.gz.asc
# NLnet Labs' release key, from https://nlnetlabs.nl/signing-keys
COPY nlnetlabs-release-key.asc /src/
WORKDIR /src
RUN gpg --dearmor -o release-key.gpg nlnetlabs-release-key.asc \
    && gpgv --keyring ./release-key.gpg unbound.tar.gz.asc unbound.tar.gz \
    && tar -xzf unbound.tar.gz
WORKDIR /src/unbound-${UNBOUND_VERSION}
# The paths of Ubuntu's build, so that both versions run with the packaged configuration.
RUN ./configure --prefix=/usr --sysconfdir=/etc --localstatedir=/var --with-chroot-dir= \
        --with-pidfile=/run/unbound.pid --with-libevent --disable-shared \
    && make -j"$(nproc)" \
    && make install DESTDIR=/out

# The packaged image with only its programs replaced.
FROM packaged AS latest

ARG UNBOUND_VERSION
COPY --from=build /out/usr/sbin/ /usr/sbin/
RUN for program in "unbound -V" "unbound-checkconf -h" "unbound-control -h"; do \
        $program 2>&1 | grep -x "Version ${UNBOUND_VERSION}" || exit 1; \
    done
