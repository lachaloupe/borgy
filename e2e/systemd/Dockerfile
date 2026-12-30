# A machine that systemd runs, for e2e/service.sh.
FROM debian:stable-slim@sha256:09afc6087a444deec19abd798c3329eb75ced50e45e37455e4fe638ef4bc84db
RUN apt-get update && apt-get install -y --no-install-recommends busybox ca-certificates curl dbus-user-session libpam-systemd procps systemd && rm -rf /var/lib/apt/lists/*
# The coverage of what systemd starts.
RUN mkdir -p /etc/systemd/system.conf.d /etc/systemd/user.conf.d && printf '[Manager]\nDefaultEnvironment=GOCOVERDIR=/cov\n' | tee /etc/systemd/system.conf.d/cov.conf >/etc/systemd/user.conf.d/cov.conf
CMD ["/lib/systemd/systemd"]
