#!/usr/bin/env bash
set -euo pipefail
domain=${1:-}
template="$(dirname "$0")/nginx.conf"
if [[ -z $domain ]]; then
    cat "$template"
    exit 0
fi
certificate="/etc/letsencrypt/live/$domain/fullchain.pem"
key="/etc/letsencrypt/live/$domain/privkey.pem"
sed -e 's/listen 127.0.0.1:8080;/listen 443 ssl;/' -e "s/server_name 127.0.0.1;/server_name $domain;/" \
        -e "/server_name /a\    ssl_certificate $certificate;\n    ssl_certificate_key $key;" \
        "$template"
cat <<NGINX
server {
    listen 8443 ssl;
    server_name $domain;
    ssl_certificate $certificate;
    ssl_certificate_key $key;
    client_max_body_size 100m;
    location / {
        proxy_pass http://127.0.0.1:8081;
        proxy_http_version 1.1;
        proxy_set_header Host \$http_host;
        proxy_set_header Upgrade \$http_upgrade;
        proxy_set_header Connection "upgrade";
        proxy_read_timeout 1h;
    }
}
NGINX
