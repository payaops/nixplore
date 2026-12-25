#!/bin/sh
# Gives the virtual machines for builds a network of their own: a namespace
# whose only way out leads to the internet. It takes the place of the address
# filter of systemd, which needs BPF and has no effect in many containers.
# See services.nixplore.builds.ownNetwork in module.nix.
#
# usage: build-network.sh up|down
set -eu

name=nixplore-build
outside=nxb0 # on this server
inside=up0   # in the namespace
gateway=10.231.77.1
address=10.231.77.2
private="0.0.0.0/8, 10.0.0.0/8, 100.64.0.0/10, 127.0.0.0/8, 169.254.0.0/16, 172.16.0.0/12, 192.168.0.0/16, 224.0.0.0/3"

# Docker and some firewalls drop forwarded packets that they do not know, and a
# rule that accepts in our own table does not change that. So their table has to
# let ours through. The rules below come before it and still drop what is not
# allowed. This works no matter who starts first, and Docker keeps the rules.
pass() {
	iptables -w "$1" FORWARD -i "$outside" -j ACCEPT &&
		iptables -w "$1" FORWARD -o "$outside" -j ACCEPT
}

down() {
	while pass -D 2>/dev/null; do :; done
	ip link delete "$outside" 2>/dev/null || true
	ip netns delete "$name" 2>/dev/null || true
	nft delete table inet nixplore_build 2>/dev/null || true
}

up() {
	# The rules come first, so there is no moment without them.
	nft -f - <<-EOF
		table inet nixplore_build {
			# No address of this server can be reached, not even the public one.
			chain input {
				type filter hook input priority -10; policy accept;
				iifname "$outside" drop
			}
			chain forward {
				type filter hook forward priority -10; policy accept;
				iifname "$outside" meta nfproto ipv6 drop
				iifname "$outside" ip daddr { $private } drop
				iifname "$outside" tcp dport 25 drop
				oifname "$outside" ct state != { established, related } drop
			}
			chain postrouting {
				type nat hook postrouting priority srcnat; policy accept;
				ip saddr $address oifname != "$outside" masquerade
			}
		}
	EOF
	ip netns add "$name"
	# The same once more inside, in case another program removes the rules above.
	ip netns exec "$name" nft -f - <<-EOF
		table inet guard {
			chain input {
				type filter hook input priority 0; policy drop;
				iifname "$inside" ct state { established, related } accept
			}
			chain output {
				type filter hook output priority 0; policy drop;
				oifname != "$inside" drop
				ip daddr { $private } drop
				tcp dport 25 drop
				meta nfproto ipv4 accept
			}
		}
	EOF
	ip link add "$outside" type veth peer name "$inside" netns "$name"
	ip address add "$gateway/30" dev "$outside"
	ip link set "$outside" up
	ip -n "$name" address add "$address/30" dev "$inside"
	ip -n "$name" link set "$inside" up
	ip -n "$name" route add default via "$gateway"
	if [ "$(cat /proc/sys/net/ipv4/ip_forward)" != 1 ]; then
		echo 1 >/proc/sys/net/ipv4/ip_forward
	fi
	# Without iptables nobody uses it to drop packets either.
	pass -I || echo "The rules for iptables could not be added. If a firewall drops forwarded packets, builds have no internet." >&2
}

case "${1-}" in
up)
	down
	# Half a network would be worse than none.
	trap 'down' EXIT
	up
	trap - EXIT
	;;
down) down ;;
*)
	echo "usage: $0 up|down" >&2
	exit 2
	;;
esac
