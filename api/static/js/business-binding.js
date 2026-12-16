// Business binding (#841). The page was rendered for one business; every
// same-origin write it makes with fetch or XMLHttpRequest says which, in
// the X-AumKeeper-Business header. The server refuses the write (409) if
// the browser's session now belongs to a different business. POST forms
// carry the same binding in a hidden _business field, added on the server.
(function () {
  "use strict";
  var me = document.currentScript;
  var business = me && me.getAttribute("data-business");
  if (!business) return;
  var HEADER = "X-AumKeeper-Business";

  function isWrite(method) {
    method = String(method || "GET").toUpperCase();
    return method !== "GET" && method !== "HEAD" && method !== "OPTIONS";
  }
  function sameOrigin(url) {
    try { return new URL(url, location.href).origin === location.origin; } catch (e) { return false; }
  }

  if (window.fetch) {
    var original = window.fetch;
    window.fetch = function (input, init) {
      try {
        var isRequest = typeof Request !== "undefined" && input instanceof Request;
        var method = (init && init.method) || (isRequest ? input.method : "GET");
        var url = isRequest ? input.url : String(input);
        if (isWrite(method) && sameOrigin(url)) {
          var headers = new Headers((init && init.headers) || (isRequest ? input.headers : undefined));
          if (!headers.has(HEADER)) headers.set(HEADER, business);
          init = Object.assign({}, init, { headers: headers });
        }
      } catch (e) { /* never block a request over the binding */ }
      return original.call(this, input, init);
    };
  }

  if (window.XMLHttpRequest) {
    var open = XMLHttpRequest.prototype.open;
    var send = XMLHttpRequest.prototype.send;
    XMLHttpRequest.prototype.open = function (method, url) {
      this._akBind = isWrite(method) && sameOrigin(url);
      return open.apply(this, arguments);
    };
    XMLHttpRequest.prototype.send = function () {
      if (this._akBind) {
        try { this.setRequestHeader(HEADER, business); } catch (e) { /* already sent */ }
      }
      return send.apply(this, arguments);
    };
  }
})();
