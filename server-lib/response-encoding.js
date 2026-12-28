"use strict";

const { AsyncLocalStorage } = require("node:async_hooks");

// Next 的 sendResponse 会移除 Content-Encoding。让代理路由能把实际编码写到当前
// HTTP 响应上。自定义服务器与 Next bundle 通过 Symbol 共享作用域，不传递正文。
const key = Symbol.for("cch.responseEncoding");
const storage = (globalThis[key] ||= new AsyncLocalStorage());

async function withEncodingTarget(response, handle) {
  const scope = { response };
  try {
    return await storage.run(scope, handle);
  } finally {
    // 后台计费任务可能比 HTTP 请求活得更久。
    scope.response = null;
  }
}

function encodingTarget() {
  return storage.getStore()?.response;
}

module.exports = { withEncodingTarget, encodingTarget };
