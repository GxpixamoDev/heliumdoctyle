#!/usr/bin/env bash
# Install the Pterodactyl-based HeliumDoctyle on a dedicated Ubuntu 24.04 VM.
set -euo pipefail
src=$(cd "$(dirname "$0")" && pwd)
app=/opt/heliumdoctyle
state=/var/lib/heliumdoctyle-install
. /etc/os-release
[[ $EUID == 0 && $ID == ubuntu && $VERSION_ID == 24.04 && $(uname -m) == x86_64 && -d /run/systemd/system ]] || { echo 'Run with sudo inside an Ubuntu 24.04 x86-64 systemd VM.' >&2; exit 1; }
install -d -m0700 "$state"
exec 9>"$state/lock"
flock -n 9 || { echo 'Installation is already running.' >&2; exit 1; }
if [[ ! -e $state/owned ]]; then
    for path in "$app" /etc/helium-node /etc/helium-agent /var/lib/helium-install /etc/nginx/sites-available/heliumdoctyle /var/lib/mysql/heliumdoctyle; do
        [[ ! -e $path ]] || { echo "Existing deployment at $path. Use a fresh VM." >&2; exit 1; }
    done
    touch "$state/owned"
fi
app_url=http://127.0.0.1:8080
domain=${HELIUM_DOMAIN:-}
if [[ -n $domain ]]; then
    [[ $domain =~ ^([a-zA-Z0-9]([a-zA-Z0-9-]*[a-zA-Z0-9])?\.)+[a-zA-Z]{2,63}$ && ${#domain} -le 253 ]] || { echo 'Invalid HELIUM_DOMAIN.' >&2; exit 1; }
    certificate="/etc/letsencrypt/live/$domain/fullchain.pem"
    key="/etc/letsencrypt/live/$domain/privkey.pem"
    [[ -r $certificate && -r $key ]] || { echo "Install the TLS certificate and key under /etc/letsencrypt/live/$domain/ first." >&2; exit 1; }
    app_url="https://$domain"
fi
if [[ -f $state/public-url && $(cat "$state/public-url") != "$app_url" ]]; then
    echo 'Use the original Panel URL when resuming this installation.' >&2; exit 1
fi
echo "$app_url" > "$state/public-url"
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get -o DPkg::Lock::Timeout=180 install -y --no-install-recommends nginx mariadb-server php8.3-fpm php-cli php-mysql php-xml php-zip php-bcmath php-curl php-mbstring php-gd composer rsync unzip curl ca-certificates
systemctl enable --now mariadb php8.3-fpm
# Earlier bootstraps placed the signed preview URL beside the source files.
# Protect any copy from an interrupted run before making the app traversable.
if [[ -f "$app/preview-url" && ! -L "$app/preview-url" ]]; then chmod 0600 "$app/preview-url"; fi
install -d "$app"
rsync -a --chown=root:root --chmod=Dugo+rx,Fugo+r,go-w --exclude=/preview-url --exclude=/panel.tar.gz --exclude=.git --exclude=.env --exclude=vendor --exclude=node_modules --exclude=bootstrap/cache --exclude=storage "$src/" "$app/"
cd "$app"
runuser -u www-data -- test -r "$app/artisan" || { echo "www-data cannot read $app/artisan after copying the Panel." >&2; exit 1; }
install -d -o www-data -g www-data storage/{logs,app/public,framework/{cache/data,sessions,views}} bootstrap/cache
cache="$state/panel-1.15.2.tar.gz"
digest=572aacdf896e2dbce3df4c42f055e77a1e419598b224b7d6ebf3bf41462af8cf
if [[ ! -f $cache ]] || ! echo "$digest  $cache" | sha256sum --status -c; then
    curl -fLSs --retry 3 https://github.com/pterodactyl/panel/releases/download/v1.15.2/panel.tar.gz -o "$cache.tmp"
    echo "$digest  $cache.tmp" | sha256sum -c
    mv "$cache.tmp" "$cache"
fi
tar --no-same-owner -xzf "$cache" public/assets
if [[ ! -f $state/db-password ]]; then (umask 077; openssl rand -hex 24 >"$state/db-password"); fi
dbpass=$(cat "$state/db-password")
mariadb <<SQL
CREATE DATABASE IF NOT EXISTS heliumdoctyle;
CREATE USER IF NOT EXISTS 'heliumdoctyle'@'localhost' IDENTIFIED BY '$dbpass';
GRANT ALL PRIVILEGES ON heliumdoctyle.* TO 'heliumdoctyle'@'localhost';
SQL
if [[ ! -f .env ]]; then
    (umask 077; sed -e "s|^APP_URL=.*|APP_URL=$app_url|" -e 's/^DB_DATABASE=.*/DB_DATABASE=heliumdoctyle/' -e 's/^DB_USERNAME=.*/DB_USERNAME=heliumdoctyle/' -e "s/^DB_PASSWORD=.*/DB_PASSWORD=$dbpass/" -e 's/^QUEUE_CONNECTION=.*/QUEUE_CONNECTION=database/' -e 's/^MAIL_MAILER=.*/MAIL_MAILER=log/' -e "s/^HASHIDS_SALT=.*/HASHIDS_SALT=$(openssl rand -hex 32)/" -e "s|^APP_KEY=.*|APP_KEY=base64:$(openssl rand -base64 32)|" .env.example > .env.new)
    if [[ -z $domain ]]; then printf '\nRECAPTCHA_ENABLED=false\n' >> .env.new; fi
    chown root:www-data .env.new; chmod 0640 .env.new; mv .env.new .env
fi
COMPOSER_HOME="${COMPOSER_HOME:-/root/.config/composer}" COMPOSER_CACHE_DIR="${COMPOSER_CACHE_DIR:-/root/.cache/composer}" COMPOSER_ALLOW_SUPERUSER=1 composer install --no-dev --no-interaction --prefer-dist --optimize-autoloader
chown -R www-data:www-data storage bootstrap/cache
runuser -u www-data -- php artisan migrate --force
password_file=${HELIUM_PASSWORD_FILE:-}
if [[ -z $password_file && ! -f $state/node.json ]]; then
    read -rp 'Administrator email: ' HELIUM_EMAIL </dev/tty
    read -rsp 'Administrator password (12+ characters): ' password </dev/tty; echo
    password_file=$(mktemp "$state/admin.XXXX")
    trap 'rm -f "$password_file"' EXIT
    printf '%s\n' "$password" >"$password_file"; unset password
fi
slots=${HELIUM_SLOTS:-4}
size=${HELIUM_DATA_GIB:-2}
[[ $size =~ ^[1-9][0-9]{0,5}$ && $slots =~ ^[1-9][0-9]?$ ]] || { echo 'Invalid storage or slot count.' >&2; exit 1; }
game_ip=${HELIUM_GAME_IP:-127.0.0.1}
if [[ -n $domain && -z ${HELIUM_GAME_IP:-} ]]; then
    game_ip=$(ip -4 route get 1.1.1.1 | awk '{for(i=1;i<NF;i++) if ($i=="src") {print $(i+1);exit}}')
fi
ip -o -4 addr show | awk '{sub(/\/.*/, "", $4); print $4}' | grep -Fxq "$game_ip" || { echo 'HELIUM_GAME_IP must be an IPv4 address assigned to this VM.' >&2; exit 1; }
settings=$(printf '%s %s %s' "$slots" "$size" "$game_ip")
if [[ -f $state/capacity && $(cat "$state/capacity") != "$settings" ]]; then
    echo 'Resume using the original slot count, disk size and game address.' >&2; exit 1
fi
echo "$settings" >"$state/capacity"
memory=$(awk '/^MemTotal:/{print int($2/1024*0.65)}' /proc/meminfo)
(umask 077; runuser -u www-data -- php deployment/heliumdoctyle/provision.php "${HELIUM_EMAIL:-}" "$memory" "$((size*1024))" "$game_ip" "$app_url" <"${password_file:-/dev/null}" >"$state/node.tmp")
mv "$state/node.tmp" "$state/node.json"
bash deployment/heliumdoctyle/render-nginx.sh "$domain" >"$state/nginx.tmp"
install -m0644 "$state/nginx.tmp" /etc/nginx/sites-available/heliumdoctyle
ln -sf ../sites-available/heliumdoctyle /etc/nginx/sites-enabled/heliumdoctyle
nginx -t
systemctl enable --now nginx
systemctl reload nginx
install -m0644 deployment/heliumdoctyle/heliumdoctyle-* /etc/systemd/system/
systemctl daemon-reload
systemctl enable --now heliumdoctyle-queue.service heliumdoctyle-schedule.timer
bash deployment/heliumdoctyle/install-native.sh --node-config "$state/node.json" --slots "$slots" --data-gib "$size"
curl -fsS "$app_url/auth/login" -o /dev/null
echo "HeliumDoctyle is ready at $app_url"
