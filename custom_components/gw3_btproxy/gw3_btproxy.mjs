import {deviceEndpoints, identify, light} from "zigbee-herdsman-converters/lib/modernExtend";
import {presets} from "zigbee-herdsman-converters/lib/exposes";

const buttonActions = {
    commandToggle: "toggle_button",
    commandOn: "double_button",
    commandOff: "triple_button",
    commandOffWithEffect: "multiple_button",
};

const fzButton = {
    cluster: "genOnOff",
    type: Object.keys(buttonActions),
    convert: (model, msg, publish, options, meta) => ({action: buttonActions[msg.type]}),
};

const fzLongButton = {
    cluster: "genIdentify",
    type: "commandIdentify",
    convert: (model, msg, publish, options, meta) => ({action: "long_button"}),
};

/** @type {import("zigbee-herdsman-converters/lib/types").DefinitionWithExtend} */
export default {
    zigbeeModel: ["Gateway 3 Zigbee router"],
    model: "ZNDMWG03LM",
    vendor: "Xiaomi",
    description: "Xiaomi Gateway 3 LED and button, hosted by gw3-btproxy",
    icon: "https://raw.githubusercontent.com/bamer/bamer-Xiaomi-Gateway-3-BTProxy-Zigbee-router/main/assets/xiaomi-gateway-3.jpg",
    fromZigbee: [fzButton, fzLongButton],
    exposes: [presets.action(["toggle_button", "double_button", "triple_button", "multiple_button", "long_button"])],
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
    ],
};
