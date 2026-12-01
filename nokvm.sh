#!/usr/bin/env bash
# Helium terminal UI for the hopingboyz/vms no-KVM launcher.
set -euo pipefail

# Use the original VM operations and config format from a verified revision.
revision=88987a17f5b44700a5f0333892cbf631ff4d3382
digest=daf8558ce2434b0925fe950c4cab41f860967ed4b5972f5fb1d1e42ca922afa1
cache=${XDG_CACHE_HOME:-$HOME/.cache}/helium-vm
mkdir -p -m 700 "$cache"
upstream="$cache/nokvm-$revision.sh"
verified() { printf '%s  %s\n' "$digest" "$1" | sha256sum --status -c; }
if [[ ! -f $upstream ]] || ! verified "$upstream"; then
    download=$(mktemp "$cache/.download.XXXXXXXX")
    trap 'rm -f -- "$download"' EXIT
    curl -fsSL --retry 3 "https://raw.githubusercontent.com/hopingboyz/vms/$revision/nokvm.sh" -o "$download"
    verified "$download" || { echo 'Upstream launcher checksum mismatch.' >&2; exit 1; }
    mv -- "$download" "$upstream"
    trap - EXIT
fi
# Import the functions, VM directory and OS catalog. Dispatch actions from our menu.
source <(sed -e '/^trap cleanup EXIT$/d' -e '/^check_dependencies$/d' -e '/^main_menu$/d' "$upstream")

accent='' bold='' dim='' green='' reset=''
if [[ -t 1 && ${TERM:-dumb} != dumb && -z ${NO_COLOR:-} ]]; then
    accent=$'\e[38;5;81m'; bold=$'\e[1m'; dim=$'\e[2m'; green=$'\e[38;5;114m'; reset=$'\e[0m'
fi

display_header() {
    [[ -z $accent ]] || printf '\033[H\033[2J'
    printf '\n  %s◆  HELIUM%s   %sVirtual machines%s\n' "$accent$bold" "$reset" "$bold" "$reset"
    printf '  %s──────────────────────────────────────────%s\n' "$dim" "$reset"
}

# Match the open disk by inode. Overlapping names like "dev" and "dev2"
# must not send the user to an unrelated SSH port.
disk_is_running() {
    local disk=$1 pid fd
    [[ -f $disk ]] || return 1
    while read -r pid; do
        for fd in /proc/"$pid"/fd/*; do
            [[ $fd -ef $disk ]] && return 0
        done
    done < <(pgrep -x qemu-system-x86 || true)
    return 1
}

# The original launcher writes KEY="value" records. Read only the connection
# fields as data when listing machines or opening a session.
vm_field() {
    sed -n "s/^${2}=\"\(.*\)\"$/\1/p" "$VM_DIR/$1.conf"
}

open_vm() {
    local name=$1
    local disk username port
    disk=$(vm_field "$name" IMG_FILE)
    username=$(vm_field "$name" USERNAME)
    port=$(vm_field "$name" SSH_PORT)
    if ! disk_is_running "$disk"; then
        printf '  %s is stopped. Use [2] Start VM to boot it.\n' "$name"
        return 0
    fi
    if [[ ! $username =~ ^[a-z_][a-z0-9_-]*$ || ! $port =~ ^[0-9]{1,5}$ ]] || ((10#$port < 1 || 10#$port > 65535)); then
        echo '  Check the SSH username and port in this VM configuration.'
        return 0
    fi
    if ! command -v ssh >/dev/null; then
        echo '  Open VM needs the OpenSSH client in the outer sandbox.'
        return 0
    fi
    printf '\n  %sOpening %s%s  ·  %s@localhost:%s\n' "$bold" "$name" "$reset" "$username" "$port"
    printf '  Type exit in the guest shell to return to Helium.\n\n'
    if ! ssh -o ConnectTimeout=8 -p "$port" -- "$username@localhost"; then
        printf '\n  SSH session closed with an error. If the guest is booting, try Open VM again.\n'
    fi
}

while true; do
    display_header
    mapfile -t machines < <(get_vm_list)
    count=${#machines[@]}
    printf '  %sMACHINES%s  %s\n\n' "$bold" "$reset" "$count"
    for index in "${!machines[@]}"; do
        name=${machines[index]}
        # Use the disk location saved in the original config, including moved VM directories.
        if disk_is_running "$(vm_field "$name" IMG_FILE)"; then
            state=Running; color=$green
        else
            state=Stopped; color=$dim
        fi
        printf '  %2d   %-21s %s%s%s\n' "$((index+1))" "$name" "$color" "$state" "$reset"
    done
    if ((count)); then
        printf '\n  %s[9] Open VM%s    Reconnect to a running guest\n' "$accent$bold" "$reset"
        printf '\n  [1] Create VM           [2] Start VM\n  [3] Stop VM             [4] VM info\n  [5] Edit configuration  [6] Delete VM\n  [7] Resize disk         [8] Performance\n'
    else
        printf '  No saved VMs in %s\n\n  [1] Create VM\n' "$VM_DIR"
    fi
    printf '  [0] Exit\n\n'
    read -rp '  Action › ' action || exit 0
    case "$action" in
        0) exit 0 ;;
        1) check_dependencies; trap cleanup EXIT; create_new_vm ;;
        [2-9])
            if ((count == 0)); then echo '  Create a VM first.'; continue; fi
            read -rp '  VM number › ' selection || exit 0
            if [[ ! $selection =~ ^[1-9][0-9]{0,8}$ ]] || ((selection > count)); then
                echo '  Choose a number from the machines list.'
            else
                name=${machines[selection-1]}
                if [[ $action == 9 ]]; then
                    open_vm "$name"
                else
                    check_dependencies
                    trap cleanup EXIT
                    case "$action" in
                        2) start_vm "$name" ;;
                        3) stop_vm "$name" ;;
                        4) show_vm_info "$name" ;;
                        5) edit_vm_config "$name" ;;
                        6) delete_vm "$name" ;;
                        7) resize_vm_disk "$name" ;;
                        8) show_vm_performance "$name" ;;
                    esac
                fi
            fi ;;
        *) echo '  Choose an action from the menu.' ;;
    esac
    read -rp '  Press Enter to continue…' || exit 0
done
