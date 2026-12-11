import { Call, Events } from "/wails/runtime.js";

const receiver = "main.Controller.";
const call = (method, ...args) => Call.ByName(receiver + method, ...args);

export const getState = () => call("GetState");
export const onState = (callback) => Events.On("dr500:state", (event) => callback(event.data));
export const connect = (host, port) => call("Connect", host, port);
export const disconnect = () => call("Disconnect");
export const legacyEnable = (address, enabled) => call("LegacyEnable", address, enabled);
export const legacyFrequency = (address, startMHz, stopMHz) => call("LegacyFrequency", address, startMHz, stopMHz);
export const legacyFrequencyQuery = (address) => call("LegacyFrequencyQuery", address);
export const legacyStatusQuery = (address) => call("LegacyStatusQuery", address);
export const batchLegacyEnable = (addresses, enabled) => call("BatchLegacyEnable", addresses, enabled);
export const batchLegacyFrequency = (entries) => call("BatchLegacyFrequency", entries);
export const narrowband = (entries) => call("Narrowband", entries);
export const previewSpecial = (request) => call("PreviewSpecial", request);
export const startSpecial = (request) => call("StartSpecial", request);
export const stopSpecial = (source) => call("StopSpecial", source);
export const setAttenuation = (request) => call("SetAttenuation", request);
export const querySpecialPAStatus = (source) => call("QuerySpecialPAStatus", source);
export const setHeartbeat = (request) => call("SetHeartbeat", request);
export const sendHeartbeat = () => call("SendHeartbeat");
export const clearLog = () => call("ClearLog");
export const saveLog = () => call("SaveLog");
