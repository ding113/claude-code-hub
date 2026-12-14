"use strict";

const path = require("node:path");
const { loadLauncherEnvironment } = require("../cluster.js");

// Resolve Next's env files before the Go process binds the public port.
// Replace this bootstrap process so signals still reach the gateway directly.
loadLauncherEnvironment();
const gateway = path.resolve(__dirname, "../.next/cch-gateway");
const cluster = path.resolve(__dirname, "../cluster.js");
process.execve(gateway, [gateway, process.execPath, cluster], process.env);
