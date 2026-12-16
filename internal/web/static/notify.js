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

  function setPushMessage(text) {
    var msg = document.getElementById("notify-push-msg");
    if (!msg) {
      return;
    }
    if (!text) {
      msg.textContent = "";
      msg.hidden = true;
      return;
    }
    msg.textContent = text;
    msg.hidden = false;
  }

  function refreshNotificationsPage() {
    if (window.htmx && typeof window.htmx.ajax === "function") {
      window.htmx.ajax("GET", "/settings/notifications", {
        target: "#chat-col",
        swap: "innerHTML"
      });
      return;
    }
    window.location.reload();
  }

  function syncPushUI() {
    var stateEl = document.getElementById("notify-push-state");
    var enableBtn = document.getElementById("notify-push-enable");
    var disableBtn = document.getElementById("notify-push-disable");
    if (!stateEl || !enableBtn || !disableBtn) {
      return;
    }
    status()
      .then(function (st) {
        if (!st.supported) {
          stateEl.textContent = "Unavailable";
          enableBtn.disabled = true;
          enableBtn.hidden = false;
          disableBtn.hidden = true;
          setPushMessage("This browser does not support Web Push notifications.");
          return;
        }
        if (st.permission === "denied") {
          stateEl.textContent = "Blocked";
          enableBtn.disabled = true;
          enableBtn.hidden = false;
          disableBtn.hidden = true;
          setPushMessage("Notifications are blocked in your browser site settings.");
          return;
        }
        if (st.subscribed) {
          stateEl.textContent = "Enabled";
          enableBtn.hidden = true;
          disableBtn.hidden = false;
          disableBtn.disabled = false;
          return;
        }
        stateEl.textContent = "Off";
        enableBtn.hidden = false;
        enableBtn.disabled = false;
        disableBtn.hidden = true;
      })
      .catch(function () {
        stateEl.textContent = "Unavailable";
      });
  }

  function syncSlackModeUI() {
    var page = document.getElementById("notify-page");
    if (!page) {
      return;
    }
    var checked = page.querySelector('input[name="mode"][data-slack-mode]:checked');
    var mode = checked ? checked.value : "connection";
    var connFields = page.querySelector("[data-slack-connection-fields]");
    var hookFields = page.querySelector("[data-slack-webhook-fields]");
    if (connFields) {
      connFields.hidden = mode === "webhook";
    }
    if (hookFields) {
      hookFields.hidden = mode !== "webhook";
    }
  }

  function initNotificationsUI() {
    if (!document.getElementById("notify-page")) {
      return;
    }
    syncPushUI();
    syncSlackModeUI();
  }

  document.addEventListener("change", function (ev) {
    if (ev.target && ev.target.matches && ev.target.matches('input[name="mode"][data-slack-mode]')) {
      syncSlackModeUI();
    }
  });

  document.addEventListener("click", function (ev) {
    var target = ev.target && ev.target.closest ? ev.target.closest("[data-push-enable], [data-push-disable]") : null;
    if (!target) {
      return;
    }
    if (target.hasAttribute("data-push-enable")) {
      var labelInput = document.getElementById("notify-push-label");
      var label = labelInput ? labelInput.value.trim() : "";
      target.disabled = true;
      setPushMessage("Enabling browser push...");
      subscribe(label)
        .then(function () {
          setPushMessage("Browser push enabled.");
          refreshNotificationsPage();
        })
        .catch(function (err) {
          target.disabled = false;
          setPushMessage(err && err.message ? err.message : "Could not enable browser push.");
          syncPushUI();
        });
      return;
    }
    if (target.hasAttribute("data-push-disable")) {
      target.disabled = true;
      setPushMessage("Disabling browser push...");
      unsubscribe()
        .then(function () {
          setPushMessage("Browser push disabled.");
          refreshNotificationsPage();
        })
        .catch(function (err) {
          target.disabled = false;
          setPushMessage(err && err.message ? err.message : "Could not disable browser push.");
          syncPushUI();
        });
    }
  });

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", initNotificationsUI);
  } else {
    initNotificationsUI();
  }
  document.addEventListener("htmx:afterSwap", function (ev) {
    var target = ev.detail && ev.detail.target;
    if (target && target.closest && target.closest(".pending")) return;
    if (target && (target.querySelector && target.querySelector("[data-push-page]") || target.matches && target.matches("[data-push-page]") || target.id === "chat-col")) {
      initNotificationsUI();
    }
  });
})();
