#!/bin/sh
# Runs e2e/service.sh in a container that systemd runs, and restarts it halfway: nothing of this machine's systemd changes.
set -eu

image=borgy-e2e-systemd
docker build --quiet --tag $image e2e/systemd >/dev/null
id=$(docker create --security-opt writable-cgroups=true --cgroupns private --tmpfs /run --tmpfs /run/lock --tmpfs /tmp \
	-v "$PWD/bin/cover/borgy:/usr/local/bin/borgy:ro" -v "$PWD/e2e:/e2e:ro" -v "$PWD/cov/e2e:/cov" $image)
# What root wrote there is for whoever runs this.
trap 'docker rm --force "$id" >/dev/null; docker run --rm -v "$PWD/cov/e2e:/cov" $image find /cov -name "cov*" -exec chown --reference=/cov {} +' EXIT

for step in before after; do
	docker start "$id" >/dev/null
	docker exec -e GOCOVERDIR=/cov "$id" timeout -s KILL 60 /e2e/service.sh $step
	docker stop --signal RTMIN+3 "$id" >/dev/null
done
