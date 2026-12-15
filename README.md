# Xiaomi Gateway 3: Bluetooth proxy & Zigbee router

[![Open your Home Assistant instance and open this repository in HACS.](https://my.home-assistant.io/badges/hacs_repository.svg)](https://my.home-assistant.io/redirect/hacs_repository/?owner=bamer&repository=bamer-Xiaomi-Gateway-3-BTProxy-Zigbee-router&category=integration)

A Home Assistant integration that puts both radios of a Xiaomi Gateway 3 (ZNDMWG03LM) to work:

- **Bluetooth proxy:** the gateway becomes an ESPHome Bluetooth proxy, for every Bluetooth device, not only Xiaomi
  ones (I use it for my eQ-3 thermostats).
- **Zigbee router:** the gateway's Zigbee chip joins your ZHA or Zigbee2MQTT network as a router and extends the mesh.
  You also get the gateway's LED as a light and its button as a remote.
- **Buzzer:** the gateway's alarm buzzer appears as a **siren** entity in this integration, with duration and
  volume control. It uses Xiaomi's local alarm command, not a Zigbee endpoint, and works with the router active.

All three run on the gateway itself. Each is optional.

## Install

You need a Xiaomi Gateway 3 (ZNDMWG03LM) with firmware 1.5.4_0090 or 1.5.7_0001. For the Zigbee router: ZHA or
Zigbee2MQTT with its own coordinator. Zigbee2MQTT also needs Home Assistant's MQTT integration and
`advanced.enable_external_js` enabled (Z2M Settings → Advanced) for the bundled LED/button definition.

1. Set up AlexxIT's [Xiaomi Gateway 3 integration](https://github.com/AlexxIT/XiaomiGateway3). It opens telnet on the
   gateway. After step 3 you can disable or remove it.
2. Click the HACS button above and download this integration. Restart Home Assistant.
3. [![Add the integration.](https://my.home-assistant.io/badges/config_flow_start.svg)](https://my.home-assistant.io/redirect/config_flow_start/?domain=gw3_btproxy)
   Enter the gateway's IP address.
4. On the integration's **Configure** page, keep **zha** or select **z2m**. For Z2M, enter its MQTT base topic
   (default `zigbee2mqtt`). Existing installations keep ZHA by default.
5. On the device "Xiaomi Gateway 3 radios", switch on **Bluetooth proxy**, **Zigbee router**, or both.
   With Z2M this also installs/updates its LED/button converter through the bridge API; it does not restart Z2M.

## Use

| Entity | What it does |
|---|---|
| **Bluetooth proxy** (switch) | On: the gateway is an ESPHome Bluetooth proxy. Off: Xiaomi's own Bluetooth app runs, as before. |
| **Zigbee router** (switch) | On: the chip joins the selected backend as a router (pairing opens for 2 minutes). Off: the chip gets the gateway's own Zigbee network back. |
| **Zigbee router state** (sensor) | `off`, `up` or `error`. |
| **Buzzer** (siren) | Sounds the gateway's buzzer for the requested duration (default 10 s) and volume (1–3). Turn off stops it. |

Both come back by themselves after a gateway reboot.

### Gateway button

| Press | Zigbee2MQTT action | ZHA command |
|---|---|---|
| Single | `toggle_button` | `toggle` |
| Double | `double_button` | `on` |
| Triple | `triple_button` | `off` |
| 4 or more | `multiple_button` | `off_with_effect` |
| Long, 2–4 s | `long_button` | `identify` |

A single click is reported after a 400 ms multi-click window. Longer presses than 4 s keep Xiaomi's own
pairing/reset behaviour and are not reported. Single, double and triple also control bound On/Off devices; multiple
and long only reach the coordinator.

- Devices paired to the gateway in Mi Home do not move to ZHA/Z2M: pair them again in the selected backend.
- With the proxy on, Xiaomi's Bluetooth sensors stop updating in AlexxIT's integration. Add them to Home Assistant's
  **Xiaomi BLE** integration instead (it needs each sensor's bindkey). To pair a new device in Mi Home, switch the
  proxy off.
- **Before you update the gateway firmware or remove this integration, switch the Zigbee router off.** Otherwise the
  chip stays a router in your Zigbee network, and nothing gives it back its own network.

[How it works](HOW_IT_WORKS.md): the router in ZHA/Z2M, the network backup, firmwares, the boot hook, recovery by hand,
development.
