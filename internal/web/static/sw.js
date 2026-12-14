"use strict";

function safeRelativeURL(raw) {
  if (typeof raw !== "string") {
    return "/";
  }
  var s = raw.trim();
  if (!s || s.charAt(0) !== "/" || s.indexOf("//") === 0 || s.indexOf("\\") !== -1) {
    return "/";
  }
  for (var i = 0; i < s.length; i++) {
    var code = s.charCodeAt(i);
    if (code < 0x20 || code === 0x7f) {
      return "/";
    }
  }
  return s;
}

self.addEventListener("install", function () {
  self.skipWaiting();
});

self.addEventListener("activate", function (event) {
  event.waitUntil(self.clients.claim());
});

self.addEventListener("push", function (event) {
  var data = {};
  if (event.data) {
    try {
      data = event.data.json();
    } catch (_) {
      try {
        var text = event.data.text();
        if (text) {
          data = { body: text };
        }
      } catch (_) {}
    }
  }
  var title = typeof data.title === "string" && data.title.trim() ? data.title.trim() : "castbot";
  var body = typeof data.body === "string" ? data.body : "";
  var tag = typeof data.tag === "string" && data.tag ? data.tag : "castbot";
  var url = safeRelativeURL(data.url);

  event.waitUntil(
    self.registration.showNotification(title, {
      body: body,
      tag: tag,
      icon: "/static/icon-192.png",
      badge: "/static/icon-192.png",
      data: { url: url }
    })
  );
});

self.addEventListener("notificationclick", function (event) {
  event.notification.close();
  var rawURL = event.notification.data && event.notification.data.url;
  var targetPath = safeRelativeURL(rawURL);
  var dest = new URL(targetPath, self.location.origin).href;

  event.waitUntil(
    self.clients.matchAll({ type: "window", includeUncontrolled: true }).then(function (list) {
      for (var i = 0; i < list.length; i++) {
        var client = list[i];
        try {
          if (new URL(client.url).origin === self.location.origin) {
            return Promise.resolve(client.focus()).then(function (focused) {
              var win = focused || client;
              if (win && typeof win.navigate === "function") {
                return win.navigate(dest);
              }
              return win;
            });
          }
        } catch (_) {}
      }
      if (typeof self.clients.openWindow === "function") {
        return self.clients.openWindow(dest);
      }
      return undefined;
    })
  );
});
