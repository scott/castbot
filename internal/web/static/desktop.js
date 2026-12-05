(function () {
  var sock = null;
  var held = false;
  var canvas = null;
  var generation = 0;
  var tries = 0;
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

  function showWait(text) {
    var wait = document.getElementById("desk-wait");
    if (wait && text) wait.textContent = text;
    var root = screen();
    if (root) root.classList.remove("live");
  }

  function connect() {
    var root = screen();
    if (!root) return;
    if (root.getAttribute("data-on") === "1" && sock && sock.readyState <= 1) {
      held = noteHeld();
      return;
    }
    canvas = root.querySelector("canvas");
    var path = root.getAttribute("data-live");
    if (!canvas || !path) return;
    root.setAttribute("data-on", "1");
    held = noteHeld();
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
        showWait("The computer is not open.");
        return;
      }
      setTimeout(function () {
        if (gen === generation) connect();
      }, 600);
    };
  }

  function pos(ev) {
    var rect = canvas.getBoundingClientRect();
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
    var p = pos(ev);
    send({ t: "down", x: p.x, y: p.y });
  });
  document.addEventListener("pointermove", function (ev) {
    if (!held || !canvas || ev.target !== canvas) return;
    var p = pos(ev);
    send({ t: "move", x: p.x, y: p.y });
  });
  document.addEventListener("pointerup", function (ev) {
    if (!held || !canvas) return;
    var p = pos(ev);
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
    send({ t: "key", key: ev.key, down: false });
  });

  document.body.addEventListener("htmx:beforeSwap", function (ev) {
    var target = ev.detail && ev.detail.target;
    if (!target || target.id !== "agent-panel") return;
    generation += 1;
    tries = 0;
    if (sock) {
      sock.close();
      sock = null;
    }
    canvas = null;
    held = false;
  });
  document.body.addEventListener("htmx:afterSwap", function () {
    connect();
  });
  connect();
})();
