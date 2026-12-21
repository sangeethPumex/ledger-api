#!/bin/sh
# Starts (or replaces) the backend container on the EC2 host, next to the Postgres container `pg` on network appnet.
# Every setting, secrets included, is read from /etc/finance/backend.env (root-owned, chmod 600; template: backend.env.example),
# so nothing secret is in this repo, in the image or on the command line.
set -eu
IMAGE=${IMAGE:-finance-app}
ENV_FILE=${ENV_FILE:-/etc/finance/backend.env}

docker network inspect appnet >/dev/null 2>&1 || docker network create appnet
docker rm -f finance-app >/dev/null 2>&1 || true
# 127.0.0.1 only: nginx in front is the one public door. The backend waits for `pg` if it is still starting.
docker run -d --name finance-app --restart unless-stopped \
  --network appnet \
  -p 127.0.0.1:8081:8081 \
  --env-file "$ENV_FILE" \
  "$IMAGE"
