# Describes a machine as key=value lines, for the server that connects to it.
say() { printf '%s=%s\n' "$1" "$2"; }

say kernel "$(uname -s)"
say machine "$(uname -m)"
say host "$(uname -n)"
say user "$(id -un)"
say home "$HOME"
# The port inside of the machine differs from the one we used when a router
# or a cloud provider forwards it.
# shellcheck disable=SC2086
set -- ${SSH_CONNECTION-}
say ssh_port "${4-}"

if [ "$(id -u)" = 0 ]; then
  say sudo root
elif command -v sudo >/dev/null 2>&1; then
  if sudo -n true 2>/dev/null; then say sudo free; else say sudo password; fi
else
  say sudo none
fi

if [ -r /etc/os-release ]; then
  (
    # shellcheck disable=SC1091
    . /etc/os-release
    say os "${ID-}"
    say version "${VERSION_ID-}"
    say name "${PRETTY_NAME-}"
    say variant "${VARIANT_ID-}"
  )
elif command -v sw_vers >/dev/null 2>&1; then
  say os macos
  say version "$(sw_vers -productVersion)"
  say name "macOS $(sw_vers -productVersion)"
fi
if [ -e /etc/NIXOS ]; then say nixos yes; fi
if [ -d /run/systemd/system ]; then say systemd yes; fi
if [ -d /sys/firmware/efi ]; then say firmware uefi; else say firmware bios; fi
if [ -r /proc/meminfo ]; then say memory "$(awk '/^MemTotal/ { print int($2 / 1024) }' /proc/meminfo)"; fi
if [ -e /run/current-system ]; then say current "$(readlink -f /run/current-system 2>/dev/null || readlink /run/current-system)"; fi
if command -v systemd-detect-virt >/dev/null 2>&1; then say container "$(systemd-detect-virt --container 2>/dev/null)"; fi

if ! command -v nix >/dev/null 2>&1; then
  for profile in /nix/var/nix/profiles/default/etc/profile.d/nix-daemon.sh "$HOME/.nix-profile/etc/profile.d/nix.sh"; do
    # shellcheck disable=SC1090
    if [ -r "$profile" ]; then . "$profile" 2>/dev/null; fi
  done
fi
if command -v nix >/dev/null 2>&1; then
  say nix "$(command -v nix)"
  say nix_version "$(nix --version 2>/dev/null | awk '{ print $NF }')"
  if nix --extra-experimental-features 'nix-command flakes' store info --json 2>/dev/null | grep -Eq '"trusted": ?(1|true)'; then
    say trusted yes
  fi
fi

if command -v lsblk >/dev/null 2>&1; then
  lsblk --nodeps --bytes --noheadings --raw --exclude 1,7,11 --output PATH,SIZE,MODEL 2>/dev/null | while read -r path size model; do
    case $path in
    /dev/zram* | /dev/md*) ;;
    *) say disk "$path $size $(printf '%b' "$model")" ;;
    esac
  done
  for link in /dev/disk/by-id/*; do
    case $link in
    */wwn-* | */nvme-eui.* | */nvme-nvme.* | */lvm-* | */dm-* | */md-* | *-part[0-9]* | */\*) ;;
    *) say link "$(readlink -f "$link") $link" ;;
    esac
  done
fi
exit 0
