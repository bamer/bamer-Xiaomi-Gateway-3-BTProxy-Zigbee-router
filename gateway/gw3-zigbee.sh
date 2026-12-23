#!/bin/sh
# Start, stop and query the Zigbee router host ("gw3-btproxy zigbee") on the gateway.
#   gw3-zigbee.sh start [-rejoin] <extended PAN id> <PAN id> <channel>
#                         start it unless it runs, then wait (up to 30 s) until it is up or gives up;
#                         -rejoin makes it leave and rejoin once at startup, to rebuild its parent/neighbor
#                         tables (use after a firmware flash, when devices refuse to pick it as a parent)
#   gw3-zigbee.sh stop    stop it; it has let go of the chip (TCP 8888) when this returns
#   gw3-zigbee.sh status  print its status
#   gw3-zigbee.sh agent   start openmiio_agent unless it runs, then print "agent up" once it serves the chip on
#                         TCP 8888 (up to 10 s), else "agent missing" (no binary) or "agent down"
#   gw3-zigbee.sh agent restart
#                         the same after a restart of openmiio_agent, which starts Xiaomi's Zigbee app again
# The last line is always the status: "<state> pid=... version=... [ieee=... nwk=...]" while it runs ("up",
# "starting", "error <why>"), "exited <its last status>" after it ended, "none" when it has not run since boot.

BIN=/data/gw3-btproxy
STATUS=/tmp/gw3-zigbee.status # /tmp is in RAM: gone after a reboot
AGENT=/data/openmiio_agent # installed by the Xiaomi Gateway 3 integration

host_pid() { ps -ww | grep "$BIN zigbee" | grep -v grep | awk '{print $1}'; }

status() {
	if [ -n "$(host_pid)" ]; then
		cat $STATUS 2>/dev/null || echo starting
	elif [ -f $STATUS ]; then
		echo "exited $(cat $STATUS)"
	else
		echo none
	fi
}

# openmiio_agent starts Xiaomi's Zigbee app, and stops it for good when something connects to TCP 8888 (the router
# host, or Home Assistant while it switches the router on or off): only a restart of openmiio_agent brings the app
# back. Started as the Xiaomi Gateway 3 integration starts it, so either integration finds it running; nothing
# starts it after a reboot unless one of them does.
agent_tcp() { netstat -tln | grep -q ':8888 '; }
agent_pid() { ps -ww | grep "$AGENT" | grep -v grep | awk '{print $1}'; }
agent_args() { ps -ww | grep "$AGENT" | grep -v grep | sed "s|^.*$AGENT ||"; }

agent_stop() {
	kill $(agent_pid)
	i=0
	while [ -n "$(agent_pid)" ] && [ $i -lt 10 ]; do sleep 1; i=$((i + 1)); done
	[ -n "$(agent_pid)" ] && kill -9 $(agent_pid) && sleep 1
}

agent() {
	[ -x $AGENT ] || { echo "agent missing"; return 1; }
	# The z3 module keeps launching the stock Zigbee app on ttyS2: the app fights our host over the serial
	# port (and speaks 115200 to a 38400 custom chip), the chip crash-loops and every proxied session dies
	# within minutes (XiaomiGateway3 issue #1805). openmiio must run WITHOUT z3. The Xiaomi Gateway 3
	# integration restarts it with z3 on its own: replace such an instance here as well.
	if [ -n "$(agent_pid)" ] && agent_args | grep -q " z3 "; then
		agent_stop
	fi
	if [ "$1" = restart ] && [ -n "$(agent_pid)" ]; then
		agent_stop
	fi
	if [ -z "$(agent_pid)" ]; then
		(trap "" HUP; $AGENT miio mqtt cache central --zigbee.tcp=8888) </dev/null >/var/log/openmiio.log 2>&1 &
	fi
	i=0
	while ! agent_tcp && [ $i -lt 10 ]; do sleep 1; i=$((i + 1)); done
	agent_tcp && echo "agent up" || { echo "agent down"; return 1; }
	# openmiio_agent leaves ixon/ixoff on ttyS2 (inherited from Lumi_Z3GatewayHost): an XOFF from the
	# chip can stop the host's TX for good and the NCP then reports EXCEEDED_MAXIMUM_ACK_TIMEOUT_COUNT.
	# status echo only: "agent <state>" must stay the last stdout line (HA parses it); details go to stderr
	stty -F /dev/ttyS2 -ixon -ixoff 2>/dev/null && echo "uart flow control off (ixon/ixoff)" >&2 || echo "uart: could not set stty on ttyS2" >&2
}

start() {
	rejoin=""
	if [ "$1" = "-rejoin" ]; then
		rejoin="-rejoin"
		shift
	fi
	[ -n "$(host_pid)" ] && return 0
	agent >/dev/null || return 1
	rm -f $STATUS
	# its log goes to syslog ("<ZB>"); hangups (telnet closed) are ignored
	(trap "" HUP; $BIN zigbee $rejoin -status $STATUS -epid "$1" -pan "$2" -channel "$3" 2>&1 | logger -t "<ZB>") \
		</dev/null >/dev/null 2>&1 &
	i=0
	while [ $i -lt 30 ]; do
		sleep 1
		i=$((i + 1))
		[ -n "$(host_pid)" ] || return 1 # ended: refused (see the status)
		case "$(cat $STATUS 2>/dev/null)" in up*) return 0 ;; esac
	done
	return 1 # still starting or retrying: it keeps trying by itself
}

stop() {
	P=$(host_pid)
	[ -n "$P" ] || return 0
	kill $P
	i=0
	while [ -n "$(host_pid)" ] && [ $i -lt 10 ]; do sleep 1; i=$((i + 1)); done
	P=$(host_pid)
	[ -n "$P" ] && kill -9 $P && sleep 1
	[ -z "$(host_pid)" ]
}

case "$1" in
start)
	if [ "$2" = "-rejoin" ]; then
		[ $# -eq 5 ] || { echo "usage: $0 start [-rejoin] <extended PAN id> <PAN id> <channel>" >&2; exit 1; }
		start -rejoin "$3" "$4" "$5"
	else
		[ $# -eq 4 ] || { echo "usage: $0 start [-rejoin] <extended PAN id> <PAN id> <channel>" >&2; exit 1; }
		start "$2" "$3" "$4"
	fi
	;;
stop) stop || echo "could not stop pid $(host_pid)" ;;
status) ;;
agent)
	agent "$2"
	exit
	;;
*)
	echo "usage: $0 start <extended PAN id> <PAN id> <channel>|stop|status|agent [restart]" >&2
	exit 1
	;;
esac
status
