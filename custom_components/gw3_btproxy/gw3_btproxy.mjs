import {commandsOnOff, deviceEndpoints, identify, light} from "zigbee-herdsman-converters/lib/modernExtend";

/** @type {import("zigbee-herdsman-converters/lib/types").DefinitionWithExtend} */
export default {
    zigbeeModel: ["Gateway 3 Zigbee router"],
    model: "ZNDMWG03LM",
    vendor: "Xiaomi",
    description: "Xiaomi Gateway 3 LED and button, hosted by gw3-btproxy",
    icon: "https://raw.githubusercontent.com/bamer/bamer-Xiaomi-Gateway-3-BTProxy-Zigbee-router/main/assets/xiaomi-gateway-3.jpg",
    extend: [
        deviceEndpoints({endpoints: {led: 1, button: 2}}),
        light({
            endpointNames: ["led"],
            brightness: false,
            color: {modes: ["xy"]},
            effect: false,
            powerOnBehavior: false,
        }),
        identify({endpointNames: ["led"]}),
        commandsOnOff({endpointNames: ["button"], commands: ["toggle"], bind: false}),
    ],
};
