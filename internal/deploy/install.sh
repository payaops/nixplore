#!/bin/sh
#
# Puts a configuration made with nixplore to use on this machine. Nix is
# installed first when the machine does not have it.
#
#   install.sh [OPTIONS] [FLAKE] [KIND/NAME]
#
# Read "install.sh --help" for everything it can do.

set -eu

# nixplore fills in these lines.
flake=''
unit=''
report=''

usage() {
  cat <<'USAGE'
Usage: install.sh [OPTIONS] [FLAKE] [KIND/NAME]

  FLAKE      archive, folder or flake reference such as github:you/config
  KIND/NAME  nixos, home, darwin, system-manager, devshell or package, and its
             name in the flake

What it does depends on the kind:

  nixos           On a machine that runs NixOS: switches to the configuration.
                  In the NixOS live system: installs NixOS on the disks.
  home            Activates a Home Manager configuration for your account.
  darwin          Switches a Mac to a nix-darwin configuration.
  system-manager  Switches another Linux distribution to a configuration.
  devshell        Opens the development shell.
  package         Installs the package for your account.

Options:

  --only-nix              install Nix and nothing else
  --install               install NixOS, also outside of the live system
  --disk [NAME=]DEVICE    install on this disk instead of the configured one
  --erase DEVICE          erase this disk without asking, can be repeated
  --passphrase-file FILE  passphrase for encrypted disks
  --boot                  nixos: use the configuration from the next start on
  --test                  nixos: use the configuration until the next start
  --dry-run               only show what would change
  --rollback SECONDS      nixos: return to the old configuration after this time
                          unless nixplore-rollback.timer is stopped
  --user NAME             home, package: the account to install for
  --store-path PATH       activate something that was built elsewhere
  --yes                   do not ask, except before disks are erased
  --force                 switch although the disks do not fit
  -h, --help              show this help
USAGE
}

# --- Talking to people -------------------------------------------------------

if [ -t 1 ]; then
  bold=$(printf '\033[1m') red=$(printf '\033[31m') green=$(printf '\033[32m')
  yellow=$(printf '\033[33m') reset=$(printf '\033[0m')
else
  bold='' red='' green='' yellow='' reset=''
fi

say() { printf '%s\n' "$*"; }

step() {
  printf '\n%s==> %s%s\n' "$bold" "$*" "$reset"
  tell running "$*"
}

warn() { printf '%swarning:%s %s\n' "$yellow" "$reset" "$*" >&2; }

die() {
  printf '%serror:%s %s\n' "$red" "$reset" "$*" >&2
  tell failed "$*"
  told=1
  exit 1
}

finish() {
  printf '\n%s%s%s\n' "$green" "$*" "$reset"
  tell succeeded "$*"
  told=1
}

# tell STATE MESSAGE shows the progress on the page of nixplore that made this
# script. It must never get in the way.
tell() {
  [ -n "$report" ] || return 0
  if command -v curl >/dev/null 2>&1; then
    curl -fsS -m 10 -o /dev/null -X POST --data-binary "$2" "$report/status?state=$1" 2>/dev/null || true
  else
    wget -q -T 10 -O /dev/null --post-data "$2" "$report/status?state=$1" 2>/dev/null || true
  fi
}

# send WHAT FILE stores what later updates have to know about this machine.
send() {
  [ -n "$report" ] || return 0
  if command -v curl >/dev/null 2>&1; then
    curl -fsS -m 20 -o /dev/null -X POST --data-binary "@$2" "$report/$1" 2>/dev/null
  else
    wget -q -T 20 -O /dev/null --post-file "$2" "$report/$1" 2>/dev/null
  fi || warn "nixplore did not take the $1 of this machine, enter it there yourself"
}

# This script often arrives through a pipe, so questions go to the terminal.
terminal=''
if (: </dev/tty) 2>/dev/null; then terminal=/dev/tty; fi

# ask QUESTION HINT sets $answer. The hint says what to do without a terminal.
ask() {
  [ -n "$terminal" ] || die "$1 There is no terminal to ask on. $2"
  printf '%s ' "$1" >"$terminal"
  IFS= read -r answer <"$terminal" || die "no answer"
}

ask_secret() {
  [ -n "$terminal" ] || die "$1 There is no terminal to ask on. $2"
  printf '%s ' "$1" >"$terminal"
  quiet=1
  stty -echo <"$terminal"
  IFS= read -r answer <"$terminal" || die "no answer"
  stty echo <"$terminal"
  quiet=''
  printf '\n' >"$terminal"
}

confirm() {
  [ -z "$yes" ] || return 0
  ask "$1 [y/N]" "Use --yes to go ahead."
  case $answer in
  y | Y | yes | Yes | YES) ;;
  *) die "stopped, nothing was activated" ;;
  esac
}

# --- Machine -----------------------------------------------------------------

has() { command -v "$1" >/dev/null 2>&1; }

root() {
  if [ "$(id -u)" = 0 ]; then
    "$@"
  elif has sudo; then
    # Keep the home folder of the user out of it.
    sudo -H "$@"
  elif has doas; then
    doas "$@"
  elif has run0; then
    run0 "$@"
  else
    die "this needs administrator rights, but there is no sudo. Run the script as root."
  fi
}

# as_account COMMAND... runs a command as the account to install for.
as_account() {
  if [ "$(id -un)" = "$account" ]; then
    "$@"
  elif has sudo; then
    sudo -H -u "$account" "$@"
  elif has runuser; then
    runuser -u "$account" -- env HOME="$(eval "printf %s ~$account")" USER="$account" "$@"
  else
    die "cannot run commands as $account, log in as that user first"
  fi
}

fetch() {
  if has curl; then
    curl -fsSL --retry 3 -o "$2" "$1"
  elif has wget; then
    wget -q -O "$2" "$1"
  else
    die "curl or wget is needed. Install one of them first, for example with: apt install curl"
  fi
}

on_nixos() { [ -e /etc/NIXOS ] || grep -qs '^ID="\{0,1\}nixos' /etc/os-release; }

on_live_system() { on_nixos && grep -qs '^VARIANT_ID="\{0,1\}installer' /etc/os-release; }

look_around() {
  os=$(uname -s)
  case $os in
  Linux | Darwin) ;;
  *) die "Nix does not run on $os. On Windows use the Windows Subsystem for Linux." ;;
  esac
  case $(uname -m) in
  x86_64 | amd64) machine=x86_64 ;;
  aarch64 | arm64) machine=aarch64 ;;
  *) machine=$(uname -m) ;;
  esac
}

# --- Nix ---------------------------------------------------------------------

find_nix() {
  if ! has nix; then
    for profile in /nix/var/nix/profiles/default/etc/profile.d/nix-daemon.sh "$HOME/.nix-profile/etc/profile.d/nix.sh"; do
      if [ -r "$profile" ]; then
        set +u
        # shellcheck disable=SC1090
        . "$profile"
        set -u
        ! has nix || break
      fi
    done
  fi
  has nix || return 1
  # sudo may use another search path.
  nix=$(command -v nix)
  nix_env=$(dirname "$nix")/nix-env
}

ensure_nix() {
  if find_nix; then return; fi
  step "Installing Nix"
  if [ "$os" = Darwin ] && [ "$machine" = x86_64 ]; then
    die "Nix has no installer for Macs with an Intel processor any more"
  fi
  say "This machine does not have Nix yet. The official installer creates /nix, the"
  say "build users and a background service. Remove it again with /nix/nix-installer uninstall."
  confirm "Install Nix?"
  fetch https://channels.nixos.org/nix-latest/nix-installer "$tmp/nix-installer" || die "cannot download the Nix installer"
  if [ "$os" = Linux ] && [ ! -d /run/systemd/system ]; then
    root sh "$tmp/nix-installer" install linux --init none --enable-flakes --no-confirm || die "the Nix installer failed"
  else
    root sh "$tmp/nix-installer" install --enable-flakes --no-confirm || die "the Nix installer failed"
  fi
  nix_is_new=1
  find_nix || die "Nix was installed, but cannot be found. Open a new terminal and start this script again."
}

run_nix() { "$nix" --extra-experimental-features 'nix-command flakes' "$@"; }

# build ATTRIBUTE sets $out.
build() {
  if [ -n "$out" ]; then return; fi # built elsewhere
  step "Building $unit"
  if [ -t 2 ]; then logs=''; else logs=--print-build-logs; fi
  # shellcheck disable=SC2086
  out=$(run_nix build --no-link --print-out-paths $logs "path:$dir#$1") || die "the build failed, the messages above say why"
}

# get_flake copies the files to $dir.
get_flake() {
  if [ -n "$out" ]; then return; fi
  [ -n "$flake" ] || die "which flake? Give an address, or see --help"
  dir=$tmp/flake
  mkdir -p "$dir"
  if [ -d "$flake" ]; then source=$flake; else source=''; fi
  [ -n "$source" ] || step "Downloading the configuration"
  case ${source:-$flake} in
  "$source") cp -R "$source/." "$dir" ;;
  http://*.tar.gz | https://*.tar.gz)
    fetch "$flake" "$tmp/flake.tar.gz" || die "cannot download $flake. The link may have expired."
    tar -xzf "$tmp/flake.tar.gz" -C "$dir" --strip-components=1
    ;;
  *)
    source=$(run_nix flake prefetch --json "$flake" | sed -n 's/.*"storePath": *"\([^"]*\)".*/\1/p') || true
    [ -n "$source" ] || die "cannot download $flake"
    cp -R "$source/." "$dir"
    chmod -R u+w "$dir"
    ;;
  esac
  [ -f "$dir/flake.nix" ] || die "$flake has no flake.nix"
  if [ "$account" != "$(id -un)" ]; then chmod -R a+rX "$dir"; fi
}

# --- NixOS -------------------------------------------------------------------

# fill_in_hardware ARGUMENTS... replaces the placeholder that nixplore puts
# where the description of the hardware belongs.
fill_in_hardware() {
  placeholder=$(grep -rlF 'Placeholder. The install script replaces this file' "$dir" 2>/dev/null | grep "/$name/" | head -n 1) || true
  if [ -z "$placeholder" ]; then return; fi
  step "Detecting the hardware"
  if grep -qF -e --no-filesystems "$placeholder"; then set -- "$@" --no-filesystems; fi
  root nixos-generate-config "$@" --show-hardware-config >"$tmp/hardware.nix" || die "nixos-generate-config failed"
  cat "$tmp/hardware.nix" >"$placeholder"
  say "Wrote $(basename "$placeholder")"
  send hardware "$tmp/hardware.nix"
}

# check_file_systems refuses a system that would not find its disks.
check_file_systems() {
  if [ -n "$force" ] || [ ! -r "$out/etc/fstab" ]; then return; fi
  missing=$(awk '$1 ~ /^\/dev\// && $4 !~ /nofail|noauto/ && $3 != "swap" { print $1, $2 }' "$out/etc/fstab" |
    while read -r device where; do [ -e "$device" ] || printf '  %s for %s\n' "$device" "$where"; done)
  if [ -n "$missing" ]; then
    say "The configuration expects disks that this machine does not have:"
    say "$missing"
    die "the machine would not start again with this configuration. It may be meant for a new installation, or for another machine. Use --force if you know better."
  fi
}

switch_nixos() {
  fill_in_hardware
  build "nixosConfigurations.\"$name\".config.system.build.toplevel"
  check_file_systems
  old=$(readlink -f /run/current-system)
  if [ "$old" = "$out" ] && [ "$action" != dry-run ]; then
    finish "This machine uses the configuration already."
    return
  fi
  step "What changes"
  run_nix store diff-closures "$old" "$out" || true
  if [ "$action" = dry-run ]; then
    root "$out/bin/switch-to-configuration" dry-activate
    finish "Nothing was changed."
    return
  fi
  confirm "Use this configuration now?"
  if [ "$action" != test ]; then
    root "$nix_env" -p /nix/var/nix/profiles/system --set "$out"
  fi
  step "Activating $unit"
  activate="$out/bin/switch-to-configuration $action"
  code=0
  if [ -d /run/systemd/system ]; then
    if [ -n "$rollback" ]; then
      root systemctl stop nixplore-rollback.timer 2>/dev/null || true
      back="$old/bin/switch-to-configuration switch"
      [ "$action" = 'test' ] || back="$nix_env -p /nix/var/nix/profiles/system --set $old && $back"
      # The clock starts after the activation, also when the connection is lost.
      activate="$activate; code=\$?; $(command -v systemd-run) --quiet --collect --unit=nixplore-rollback --on-active=$rollback --timer-property=AccuracySec=1s /bin/sh -c '$back'; exit \$code"
      say "The machine returns to the old configuration after $rollback seconds, unless it can still be reached."
    fi
    # In a unit of its own, so that it goes on when the connection breaks.
    root systemd-run -E LOCALE_ARCHIVE -E NIXOS_INSTALL_BOOTLOADER=0 --collect --no-ask-password --quiet \
      --pipe --wait --service-type=exec --unit=nixplore-switch /bin/sh -c "$activate" || code=$?
  else
    root sh -c "$activate" || code=$?
  fi
  case $code in
  0) ;;
  4)
    tell failed "The configuration is active, but some services did not start."
    told=1
    warn "the configuration is active, but some services did not start, see above"
    exit 4
    ;;
  *) die "the activation failed, see above. Go back with: nixos-rebuild switch --rollback" ;;
  esac
  case $action in
  boot) finish "The configuration is used from the next start on." ;;
  test) finish "The configuration is active until the next start." ;;
  *) finish "The configuration is active. Go back with: sudo nixos-rebuild switch --rollback" ;;
  esac
}

firmware_name() { case $1 in uefi) echo UEFI ;; *) echo "a legacy BIOS" ;; esac; }

show_disks() { lsblk --nodeps --exclude 1,7,11 --output PATH,SIZE,MODEL,SERIAL | grep -v ^/dev/zram >"${terminal:-/dev/stderr}" || true; }

# stable_name DEVICE prints a name that stays the same when disks are added.
stable_name() {
  for link in /dev/disk/by-id/*; do
    case $link in
    */wwn-* | */nvme-eui.* | */nvme-nvme.* | */lvm-* | */dm-* | */md-* | *-part[0-9]*) continue ;;
    esac
    if [ "$(readlink -f "$link")" = "$1" ]; then
      printf '%s\n' "$link"
      return
    fi
  done
  printf '%s\n' "$1"
}

# choose_disk NAME DEVICE sets $chosen.
choose_disk() {
  chosen=$(printf '%s\n' "$disks" | sed -n "s|^$1=||p" | tail -n 1)
  if [ -z "$chosen" ] && [ "$disk_count" = 1 ]; then
    chosen=$(printf '%s\n' "$disks" | grep -v = | tail -n 1) || true
  fi
  if [ -z "$chosen" ] && [ -b "$2" ]; then chosen=$2; fi
  while [ -z "$chosen" ] || [ ! -b "$chosen" ]; do
    if [ -n "$chosen" ]; then say "There is no disk $chosen in this machine."; else say "The configuration names $2, which this machine does not have."; fi
    show_disks
    ask "Which disk should be used as \"$1\"?" "Use --disk $1=/dev/…"
    chosen=$answer
    case $chosen in /*) ;; ?*) chosen=/dev/$chosen ;; esac
  done
  if lsblk --noheadings --output MOUNTPOINTS "$chosen" | grep -q '[^[:space:]]'; then
    die "$chosen is in use. It may be the disk this system was started from."
  fi
}

prepare_disks() {
  # The first line says what the boot loader is made for. Then follows one line
  # per disk: its name, a space and the device.
  # shellcheck disable=SC2016
  layout=$(run_nix eval --raw "path:$dir#nixosConfigurations.\"$name\".config" --apply \
    'c: let
      grub = c.boot.loader.grub;
      sector = builtins.any (b: builtins.any (d: d != "nodev") b.devices) grub.mirroredBoots;
      firmware = if c.boot.loader.systemd-boot.enable then "uefi" else if !grub.enable || grub.efiSupport && sector then "any" else if grub.efiSupport then "uefi" else "bios";
      disks = c.disko.devices.disk or { };
    in builtins.concatStringsSep "\n" ([ firmware ] ++ builtins.map (n: "${n} ${disks.${n}.device}") (builtins.attrNames disks))') || die "the configuration has errors, see above"
  firmware=$(printf '%s\n' "$layout" | head -n 1)
  layout=$(printf '%s\n' "$layout" | tail -n +2)
  if [ -d /sys/firmware/efi ]; then boots=uefi; else boots=bios; fi
  if [ -z "$force" ] && [ "$firmware" != any ] && [ "$firmware" != "$boots" ]; then
    die "this machine starts with $(firmware_name $boots), but the configuration is made for $(firmware_name "$firmware"), so it would not start. In nixplore, change the firmware of the disk layout to \"Both\" (hybrid), then run this again. Use --force if you know better."
  fi
  if [ -z "$layout" ]; then
    mountpoint -q /mnt || die "the configuration does not say how to partition the disks. Choose a disk layout in nixplore, or mount the disks below /mnt yourself."
    say "Installing on the disks that are mounted below /mnt."
    return
  fi
  disk_count=$(printf '%s\n' "$layout" | wc -l | tr -d ' ')
  selected=''
  printf '%s\n' "$layout" >"$tmp/layout"
  while read -r disk device <&3; do
    choose_disk "$disk" "$device"
    new=$(stable_name "$(readlink -f "$chosen")")
    if [ "$chosen" = "$device" ]; then new=$device; fi
    if [ "$new" != "$device" ]; then
      files=$(grep -rlF "\"$device\"" "$dir" --include='*.nix') || die "cannot find $device in the files of the flake"
      printf '%s\n' "$files" | while read -r file; do sed -i "s|\"$device\"|\"$new\"|g" "$file"; done
      say "Using $new as \"$disk\" instead of $device."
      printf '%s %s\n' "$disk" "$new" >>"$tmp/disks"
    fi
    selected="$selected$new
"
  done 3<"$tmp/layout"
  repeated=$(printf '%s' "$selected" | sort | uniq -d)
  [ -z "$repeated" ] || die "$repeated was chosen twice"

  step "Erasing disks"
  for device in $selected; do lsblk --output PATH,SIZE,FSTYPE,LABEL,MODEL "$device"; done
  for device in $selected; do
    if printf '%s\n' "$erase" | grep -qxF -e "$device" -e "$(readlink -f "$device")"; then continue; fi
    short=$(readlink -f "$device")
    ask "${bold}Everything on $short will be lost.${reset} Type $short to go on:" "Use --erase $short"
    [ "$answer" = "$short" ] || die "stopped, nothing was erased"
  done

  if grep -rqF /tmp/secret.key "$dir" --include='*.nix' && [ ! -s /tmp/secret.key ]; then
    if [ -n "$passphrase_file" ]; then
      passphrase=$(cat "$passphrase_file")
    else
      while :; do
        ask_secret "Choose a passphrase for the encrypted disk:" "Use --passphrase-file."
        passphrase=$answer
        ask_secret "Repeat it:" ""
        if [ -n "$passphrase" ] && [ "$passphrase" = "$answer" ]; then break; fi
        say "The passphrases are empty or differ, try again."
      done
    fi
    (umask 077 && printf %s "$passphrase" >"$tmp/secret.key")
    root cp "$tmp/secret.key" /tmp/secret.key
    root chmod 600 /tmp/secret.key
    secret_written=1
  fi

  script=$(run_nix build --no-link --print-out-paths "path:$dir#nixosConfigurations.\"$name\".config.system.build.diskoScript") || die "the disk layout has errors, see above"
  step "Creating partitions and file systems"
  root "$script" || die "the disks could not be prepared, see above"
  if [ -s "$tmp/disks" ]; then send disks "$tmp/disks"; fi
}

install_nixos() {
  has nixos-install || die "start the machine from the NixOS live system first, see https://nixos.org/download"
  prepare_disks
  fill_in_hardware --root /mnt
  step "Copying the configuration to /etc/nixos"
  root mkdir -p /mnt/etc/nixos
  root cp -R "$dir/." /mnt/etc/nixos
  step "Installing NixOS, this takes a while"
  root nixos-install --root /mnt --no-root-passwd --no-channel-copy --flake "path:/mnt/etc/nixos#$name" || die "nixos-install failed, see above. The disks are mounted below /mnt."
  # shellcheck disable=SC2016
  login=$(run_nix eval --raw "path:$dir#nixosConfigurations.\"$name\".config" --apply \
    'c: if c.services.getty.autologinUser != null || builtins.any (u: builtins.any (p: u.${p} or null != null) [ "hashedPassword" "hashedPasswordFile" "password" "passwordFile" "initialPassword" "initialHashedPassword" ] || u.openssh.authorizedKeys.keys != [ ]) (builtins.attrValues c.users.users) then "yes" else "no"' 2>/dev/null) || login=yes
  if [ "$login" = no ]; then
    say "No account has a password yet. Choose one for root:"
    [ -z "$terminal" ] || root nixos-enter --root /mnt -c 'passwd root' <"$terminal" || warn "root has no password"
  fi
  sync # people may cut the power right away
  if [ -n "$layout" ] && has zpool && [ -n "$(root zpool list -H -o name 2>/dev/null)" ]; then
    # The new system only imports pools that nobody else uses.
    if ! root umount -R /mnt || ! root zpool export -a; then
      warn "the ZFS pool could not be exported. If the new system does not find it, start it once with the kernel parameter zfs_force=1"
    fi
  fi
  finish "NixOS is installed. Remove the installation medium and restart: reboot"
}

use_nixos() {
  if [ -n "$install" ] || on_live_system; then
    install_nixos
  elif on_nixos; then
    switch_nixos
  elif [ "$os" = Darwin ]; then
    die "$unit is a NixOS system, it does not run on a Mac"
  else
    die "this machine does not run NixOS. To replace the system, start the machine from the NixOS live system and run this script there, or use \"Erase and install over SSH\" in nixplore. To manage only a part of this system, make a home or system-manager configuration."
  fi
}

# --- Everything else ---------------------------------------------------------

use_home() {
  build "homeConfigurations.\"$name\".activationPackage"
  if [ "$action" = dry-run ]; then
    as_account env USER="$account" DRY_RUN=1 "$out/activate"
    finish "Nothing was changed."
    return
  fi
  confirm "Activate this configuration for $account?"
  step "Activating $unit"
  as_account env USER="$account" HOME_MANAGER_BACKUP_EXT=backup "$out/activate" || die "the activation failed, see above"
  finish "The configuration is active for $account. Open a new terminal to use it. Files that were in the way got the ending .backup"
}

use_darwin() {
  [ "$os" = Darwin ] || die "$unit is a configuration for a Mac"
  build "darwinConfigurations.\"$name\".system"
  if [ "$action" = dry-run ]; then
    [ ! -e /run/current-system ] || run_nix store diff-closures "$(readlink /run/current-system)" "$out"
    finish "Nothing was changed."
    return
  fi
  confirm "Switch this Mac to the configuration?"
  step "Activating $unit"
  # nix-darwin manages this file from now on, and refuses to replace files it
  # does not know.
  if [ -n "$nix_is_new" ] && [ -f /etc/nix/nix.conf ] && [ ! -L /etc/nix/nix.conf ]; then
    root mv /etc/nix/nix.conf /etc/nix/nix.conf.before-nix-darwin
  fi
  root "$nix_env" -p /nix/var/nix/profiles/system --set "$out"
  root "$out/activate" || die "the activation failed, see above"
  finish "The configuration is active. Open a new terminal to use it. Go back with: sudo darwin-rebuild --rollback"
}

use_system_manager() {
  [ "$os" = Linux ] || die "$unit is a configuration for Linux"
  if on_nixos; then die "$unit is meant for other distributions, NixOS has its own configuration"; fi
  [ -d /run/systemd/system ] || die "system-manager needs systemd, which does not run on this machine"
  build "systemConfigs.\"$name\""
  if [ "$action" = dry-run ]; then
    finish "Nothing was changed. The result is $out"
    return
  fi
  confirm "Switch this machine to the configuration?"
  step "Activating $unit"
  engine=$out/bin/system-manager-engine
  root "$engine" register --store-path "$out" || die "the configuration could not be registered"
  root "$engine" activate --store-path "$out" || die "the activation failed, see above"
  finish "The configuration is active. Remove it again with: sudo $engine deactivate"
}

use_shell() {
  [ -n "$terminal" ] || die "a development shell needs a terminal"
  step "Opening the shell"
  told=1
  tell succeeded "The shell was opened."
  run_nix develop "path:$dir#$name" <"$terminal"
}

use_package() {
  reference="path:$dir#$name"
  case $flake in
  # With a permanent address the package can be updated later.
  http*/archive/*.tar.gz) reference="$flake#$name" ;;
  esac
  if [ "$action" = dry-run ]; then
    run_nix build --dry-run "$reference"
    finish "Nothing was changed."
    return
  fi
  step "Installing $name for $account"
  if ! as_account "$nix" --extra-experimental-features 'nix-command flakes' profile add "$reference"; then
    # Older versions know the command by another name.
    as_account "$nix" --extra-experimental-features 'nix-command flakes' profile install "$reference" || die "the installation failed, see above"
  fi
  finish "$name is installed. Open a new terminal to use it. Remove it again with: nix profile remove $name"
}

# --- Start -------------------------------------------------------------------

cleanup() {
  code=$?
  trap - EXIT
  if [ -n "$quiet" ]; then stty echo <"$terminal" || true; fi
  if [ -n "$secret_written" ]; then root rm -f /tmp/secret.key || true; fi
  rm -rf "$tmp"
  if [ "$code" != 0 ] && [ -z "$told" ]; then tell failed "The script stopped with code $code."; fi
  exit "$code"
}

main() {
  action=switch install='' only_nix='' yes='' force='' out='' dir=''
  account='' rollback='' disks='' erase='' passphrase_file=''
  nix='' nix_env='' nix_is_new='' told='' quiet='' secret_written='' disk_count=0

  while [ $# -gt 0 ]; do
    case $1 in
    --disk | --erase | --passphrase-file | --rollback | --user | --store-path)
      [ $# -ge 2 ] || die "$1 needs a value"
      case $1 in
      --disk) disks="$disks
$2" ;;
      --erase) erase="$erase
$2" ;;
      --passphrase-file) passphrase_file=$2 ;;
      --rollback) rollback=$2 ;;
      --user) account=$2 ;;
      --store-path) out=$2 ;;
      esac
      shift
      ;;
    --only-nix) only_nix=1 ;;
    --install) install=1 ;;
    --boot) action=boot ;;
    --test) action='test' ;;
    --dry-run) action=dry-run ;;
    --yes | -y) yes=1 ;;
    --force) force=1 ;;
    -h | --help)
      usage
      exit 0
      ;;
    -*) die "unknown option $1, see --help" ;;
    nixos/* | home/* | darwin/* | system-manager/* | devshell/* | package/* | module/*) unit=$1 ;;
    *) flake=$1 ;;
    esac
    shift
  done
  case $rollback in *[!0-9]*) die "--rollback needs a number of seconds" ;; esac

  tmp=$(mktemp -d "${TMPDIR:-/tmp}/nixplore.XXXXXX")
  chmod 755 "$tmp"
  trap cleanup EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM HUP

  look_around
  if [ -z "$account" ]; then
    account=$(id -un)
    if [ "$account" = root ] && [ -n "${SUDO_USER-}" ]; then account=$SUDO_USER; fi
  fi

  ensure_nix
  if [ -n "$only_nix" ]; then
    finish "$(run_nix --version) is ready. Open a new terminal to use it."
    return
  fi

  [ -n "$unit" ] || die "what should be used? Name it as kind/name, for example nixos/laptop"
  name=${unit#*/}
  get_flake
  case $unit in
  nixos/*) use_nixos ;;
  home/*) use_home ;;
  darwin/*) use_darwin ;;
  system-manager/*) use_system_manager ;;
  devshell/*) use_shell ;;
  package/*) use_package ;;
  *) die "$unit cannot be installed. Modules are imported by other configurations." ;;
  esac
}

main "$@"
