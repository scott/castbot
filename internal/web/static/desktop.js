(function () {
  var sock = null;
  var held = false;
  var canvas = null;
  var generation = 0;
  var tries = 0;
  var expanded = false;
  var keys = {
    Enter: 1, Tab: 1, Escape: 1, Backspace: 1,
    ArrowLeft: 1, ArrowRight: 1, ArrowUp: 1, ArrowDown: 1,
    Home: 1, End: 1, PageUp: 1, PageDown: 1, Delete: 1
  };

  function screen() {
    return document.getElementById("desktop-screen");
  }

  function noteHeld() {
    var note = document.getElementById("desk-note");
    return !!(note && note.getAttribute("data-held") === "1");
  }

  function syncSwitch() {
    held = noteHeld();
    var action = document.querySelector("[data-desk-action]");
    var btn = document.querySelector("[data-desk-switch]");
    if (!action || !btn) return;
    if (held) {
      action.value = "release";
      btn.textContent = "Give back";
      btn.className = "btn sm";
    } else {
      action.value = "take";
      btn.textContent = "Take control";
      btn.className = "btn sm pri";
    }
  }

  function showWait(text) {
    var wait = document.getElementById("desk-wait");
    if (wait && text) wait.textContent = text;
    var root = screen();
    if (root) root.classList.remove("live");
  }

  function zoomBtn() {
    var root = screen();
    return root ? root.querySelector("[data-desk-expand]") : null;
  }

  function setZoomLabel() {
    var btn = zoomBtn();
    if (!btn) return;
    var root = screen();
    var kind = (root && root.getAttribute("data-kind")) || "computer";
    btn.setAttribute("aria-label", expanded ? "Shrink " + kind : "Expand " + kind);
  }

  function expand() {
    var root = screen();
    var modal = document.getElementById("desk-modal");
    var body = document.getElementById("desk-modal-body");
    if (!root || !modal || !body || expanded) return;
    body.appendChild(root);
    modal.hidden = false;
    document.body.classList.add("p-desk");
    expanded = true;
    setZoomLabel();
    var btn = zoomBtn();
    if (btn) btn.focus();
  }

  function shrink() {
    var root = screen();
    var home = document.getElementById("desk-home");
    var modal = document.getElementById("desk-modal");
    if (!expanded) return;
    if (root && home) home.appendChild(root);
    if (modal) modal.hidden = true;
    document.body.classList.remove("p-desk");
    expanded = false;
    setZoomLabel();
    var btn = zoomBtn();
    if (btn) btn.focus();
  }

  function teardown() {
    shrink();
    generation += 1;
    tries = 0;
    if (sock) {
      sock.close();
      sock = null;
    }
    canvas = null;
    held = false;
  }

  function connect() {
    var root = screen();
    if (!root) return;
    if (root.getAttribute("data-on") === "1" && sock && sock.readyState <= 1) {
      syncSwitch();
      return;
    }
    if (sock) {
      sock.close();
      sock = null;
    }
    canvas = root.querySelector("canvas");
    var path = root.getAttribute("data-live");
    if (!canvas || !path) return;
    root.setAttribute("data-on", "1");
    syncSwitch();
    var gen = ++generation;
    var proto = location.protocol === "https:" ? "wss://" : "ws://";
    var ctx = canvas.getContext("2d");
    sock = new WebSocket(proto + location.host + path);
    sock.binaryType = "blob";
    sock.onmessage = function (ev) {
      if (gen !== generation) return;
      tries = 0;
      if (typeof ev.data === "string") {
        try {
          var msg = JSON.parse(ev.data);
          if (msg && msg.t === "status") {
            held = !!msg.held;
            var note = document.getElementById("desk-note");
            if (note) note.setAttribute("data-held", held ? "1" : "0");
            syncSwitch();
            if (msg.note) showWait(msg.note);
          }
        } catch (err) {}
        return;
      }
      createImageBitmap(ev.data).then(function (bmp) {
        if (gen !== generation || !canvas) {
          bmp.close();
          return;
        }
        ctx.drawImage(bmp, 0, 0, canvas.width, canvas.height);
        bmp.close();
        var box = screen();
        if (box) box.classList.add("live");
      }).catch(function () {});
    };
    sock.onclose = function () {
      if (gen !== generation) return;
      tries += 1;
      root.removeAttribute("data-on");
      if (!screen() || tries > 8) {
        var closed = (root && root.getAttribute("data-closed")) || "The computer is not open.";
        showWait(closed);
        return;
      }
      setTimeout(function () {
        if (gen === generation) connect();
      }, 600);
    };
  }

  var cachedRect = null;
  var moveRAF = 0;
  var pendingMove = null;

  function dropRect() {
    cachedRect = null;
  }
  window.addEventListener("resize", dropRect, { passive: true });
  window.addEventListener("scroll", dropRect, { passive: true, capture: true });

  function pos(ev, useCache) {
    var rect = (useCache && cachedRect) ? cachedRect : canvas.getBoundingClientRect();
    cachedRect = rect;
    var w = rect.width || 1;
    var h = rect.height || 1;
    return {
      x: Math.round((ev.clientX - rect.left) * (canvas.width / w)),
      y: Math.round((ev.clientY - rect.top) * (canvas.height / h))
    };
  }

  function send(obj) {
    if (!held || !sock || sock.readyState !== 1) return;
    sock.send(JSON.stringify(obj));
  }

  document.addEventListener("pointerdown", function (ev) {
    if (!held || !canvas || ev.target !== canvas) return;
    try { canvas.setPointerCapture(ev.pointerId); } catch (err) {}
    var p = pos(ev, false);
    send({ t: "down", x: p.x, y: p.y });
  });
  document.addEventListener("pointermove", function (ev) {
    if (!held || !canvas || ev.target !== canvas) return;
    pendingMove = { clientX: ev.clientX, clientY: ev.clientY };
    if (moveRAF) return;
    moveRAF = window.requestAnimationFrame(function () {
      moveRAF = 0;
      if (!pendingMove || !held || !canvas) return;
      var p = pos(pendingMove, true);
      pendingMove = null;
      send({ t: "move", x: p.x, y: p.y });
    });
  });
  document.addEventListener("pointerup", function (ev) {
    if (!held || !canvas) return;
    pendingMove = null;
    var p = pos(ev, false);
    send({ t: "up", x: p.x, y: p.y });
  });
  function typing(ev) {
    var el = ev.target;
    if (!el || !el.tagName) return false;
    var tag = el.tagName;
    return tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || el.isContentEditable;
  }

  function deskKey(ev) {
    if (!held || !screen() || typing(ev)) return false;
    if (ev.ctrlKey || ev.metaKey || ev.altKey) return false;
    if (ev.key === "Shift" || keys[ev.key] || ev.key.length === 1) return true;
    return false;
  }
  document.addEventListener("keydown", function (ev) {
    if (!deskKey(ev) || ev.repeat) return;
    ev.preventDefault();
    send({ t: "key", key: ev.key, down: true });
  });
  document.addEventListener("keyup", function (ev) {
    if (!deskKey(ev)) return;
    ev.preventDefault();
    send({ t: "key", key: ev.key, down: false });
  });

  document.addEventListener("click", function (ev) {
    var t = ev.target;
    if (!t || !t.closest) return;
    if (t.closest("[data-desk-shrink]")) {
      ev.preventDefault();
      shrink();
      return;
    }
    var zoom = t.closest("[data-desk-expand]");
    if (zoom) {
      ev.preventDefault();
      if (expanded) shrink();
      else expand();
    }
  });

  document.body.addEventListener("htmx:beforeSwap", function (ev) {
    var target = ev.detail && ev.detail.target;
    if (!target || (target.id !== "agent-panel" && target.id !== "stage")) return;
    teardown();
  });
  document.body.addEventListener("htmx:afterSwap", function (ev) {
    var target = ev.detail && ev.detail.target;
    if (target && target.closest && target.closest(".pending")) return;
    if (target && target.id === "desk-note") {
      syncSwitch();
      return;
    }
    connect();
  });

  window.castbotDesk = {
    expand: expand,
    shrink: shrink,
    close: teardown,
    isOpen: function () { return expanded; }
  };

  connect();
})();
