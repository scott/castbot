(function () {
  "use strict";

  function csrfToken() {
    var meta = document.querySelector('meta[name="csrf-token"]');
    return meta ? meta.getAttribute("content") || "" : "";
  }

  function base64URLToUint8Array(base64url) {
    var pad = "=".repeat((4 - (base64url.length % 4)) % 4);
    var b64 = (base64url + pad).replace(/-/g, "+").replace(/_/g, "/");
    var raw = window.atob(b64);
    var out = new Uint8Array(raw.length);
    for (var i = 0; i < raw.length; i++) {
      out[i] = raw.charCodeAt(i);
    }
    return out;
  }

  function arrayBufferToBase64URL(buf) {
    var bytes = new Uint8Array(buf);
    var bin = "";
    for (var i = 0; i < bytes.length; i++) {
      bin += String.fromCharCode(bytes[i]);
    }
    return window.btoa(bin).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
  }

  function supported() {
    return Boolean(
      typeof window !== "undefined" &&
      "serviceWorker" in navigator &&
      "PushManager" in window &&
      "Notification" in window
    );
  }

  function extractKeys(sub) {
    var json = typeof sub.toJSON === "function" ? sub.toJSON() : null;
    if (json && json.keys && json.keys.p256dh && json.keys.auth) {
      return { p256dh: json.keys.p256dh, auth: json.keys.auth };
    }
    var p256dh = typeof sub.getKey === "function" ? sub.getKey("p256dh") : null;
    var auth = typeof sub.getKey === "function" ? sub.getKey("auth") : null;
    if (!p256dh || !auth) {
      throw new Error("Push subscription keys are unavailable");
    }
    return {
      p256dh: arrayBufferToBase64URL(p256dh),
      auth: arrayBufferToBase64URL(auth)
    };
  }

  function status() {
    if (!supported()) {
      return Promise.resolve({
        supported: false,
        permission: "unsupported",
        subscribed: false
      });
    }
    return navigator.serviceWorker
      .getRegistration("/")
      .then(function (reg) {
        if (!reg || !reg.pushManager) {
          return null;
        }
        return reg.pushManager.getSubscription();
      })
      .then(function (sub) {
        return {
          supported: true,
          permission: Notification.permission,
          subscribed: Boolean(sub)
        };
      });
  }

  function subscribe(label) {
    if (!supported()) {
      return Promise.reject(new Error("Web Push is not supported in this browser"));
    }
    var permPromise =
      Notification.permission === "granted"
        ? Promise.resolve("granted")
        : Notification.requestPermission();

    return permPromise
      .then(function (perm) {
        if (perm !== "granted") {
          throw new Error("Notification permission was not granted");
        }
        return navigator.serviceWorker.register("/sw.js", { scope: "/" });
      })
      .then(function () {
        return navigator.serviceWorker.ready;
      })
      .then(function (reg) {
        return fetch("/settings/notifications/vapid-key", {
          method: "GET",
          credentials: "same-origin",
          headers: { Accept: "application/json" }
        })
          .then(function (res) {
            if (!res.ok) {
              throw new Error("Failed to load push key");
            }
            return res.json();
          })
          .then(function (data) {
            if (!data || !data.publicKey) {
              throw new Error("Missing push public key");
            }
            return reg.pushManager.getSubscription().then(function (existing) {
              if (existing) {
                return existing;
              }
              return reg.pushManager.subscribe({
                userVisibleOnly: true,
                applicationServerKey: base64URLToUint8Array(data.publicKey)
              });
            });
          });
      })
      .then(function (sub) {
        var keys = extractKeys(sub);
        return fetch("/settings/notifications/push/subscribe", {
          method: "POST",
          credentials: "same-origin",
          headers: {
            "Content-Type": "application/json",
            "X-CSRF-Token": csrfToken()
          },
          body: JSON.stringify({
            endpoint: sub.endpoint,
            keys: keys,
            label: typeof label === "string" ? label : ""
          })
        }).then(function (res) {
          if (!res.ok) {
            throw new Error("Failed to save push subscription");
          }
          return res.json();
        });
      });
  }

  function unsubscribe() {
    if (!supported()) {
      return Promise.resolve({ ok: true });
    }
    return navigator.serviceWorker
      .getRegistration("/")
      .then(function (reg) {
        if (!reg || !reg.pushManager) {
          return null;
        }
        return reg.pushManager.getSubscription();
      })
      .then(function (sub) {
        if (!sub) {
          return { ok: true };
        }
        var endpoint = sub.endpoint;
        return sub.unsubscribe().then(function () {
          return fetch("/settings/notifications/push/unsubscribe", {
            method: "POST",
            credentials: "same-origin",
            headers: {
              "Content-Type": "application/json",
              "X-CSRF-Token": csrfToken()
            },
            body: JSON.stringify({ endpoint: endpoint })
          }).then(function (res) {
            if (!res.ok) {
              throw new Error("Failed to remove push subscription");
            }
            return res.json();
          });
        });
      });
  }

  window.castbotPush = {
    supported: supported,
    status: status,
    subscribe: subscribe,
    unsubscribe: unsubscribe
  };
})();
