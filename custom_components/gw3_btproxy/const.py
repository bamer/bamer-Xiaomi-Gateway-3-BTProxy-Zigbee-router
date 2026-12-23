"""Constants for the Xiaomi Gateway 3 BT proxy integration."""

DOMAIN = "gw3_btproxy"

CONF_ZIGBEE_ROUTER = "zigbee_router"  # option: keep the gateway's Zigbee chip running as a router
CONF_ZIGBEE_IEEE = "zigbee_ieee"  # data: links this device to the Zigbee backend's device for the chip
CONF_ZIGBEE_BACKEND = "zigbee_backend"  # option: zha (default, for existing entries) or z2m
CONF_ZIGBEE_JOIN_PERMIT = "zigbee_join_permit"  # option: open the backend's pairing window while the chip joins
CONF_Z2M_BASE_TOPIC = "z2m_base_topic"  # option: Zigbee2MQTT mqtt.base_topic
BACKEND_ZHA = "zha"
BACKEND_Z2M = "z2m"
DEFAULT_Z2M_BASE_TOPIC = "zigbee2mqtt"

API_PORT = 6053  # ESPHome native API of gw3-btproxy
ZIGBEE_PORT = 8888  # openmiio_agent serves the Zigbee chip here

# Only this model is tested: the proxy, the GPIO31 chip reset and the boot hook are specific to its hardware
# and firmware. Other gateways the Xiaomi Gateway 3 integration supports may differ, so they are refused.
SUPPORTED_MODELS = ("lumi.gateway.mgl03",)
# Gateway firmwares tested on the device (proxy, switch script, boot hook, Zigbee router). Others are refused:
# older ones supervise Xiaomi's Bluetooth app and reset the chip differently, and have no hardware flow control.
SUPPORTED_FIRMWARES = ("1.5.4_0090", "1.5.7_0001")

GW_DIR = "/data"
GW_FILES = ("gw3-btproxy", "gw3-btproxy.sh", "gw3-zigbee.sh")  # installed from ./bin into GW_DIR
# The boot hook (./bin/startup.sh): /etc/init.d/rcS runs it instead of the stock startup.sh. It keeps telnet open and
# restores the Bluetooth mode after a reboot, so the gateway needs no other integration after the setup.
HOOK = "startup.sh"
HOOK_PATH = "/data/scripts/startup.sh"
HOOK_MARK = "Boot hook for gw3-btproxy"  # in every version of it: a hook without it is someone else's

UPDATE_INTERVAL = 120  # seconds
