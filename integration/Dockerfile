FROM ubuntu:24.04

RUN apt-get update \
    && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends unbound dns-root-data \
    && useradd --system --user-group --groups unbound unbound-manager \
    && install -o unbound -g unbound -m 644 /usr/share/dns/root.key /var/lib/unbound/root.key
