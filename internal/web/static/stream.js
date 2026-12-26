(function () {
  var stick = true;
  var lastBox = null;
  var lastTop = 0;
  var observedBox = null;
  var observedMsgs = null;
  var ro = typeof ResizeObserver === "function" ? new ResizeObserver(function () {
    if (stick) scrollSoon();
  }) : null;
  function observeLayout(el) {
    if (!ro) return;
    var msgs = document.getElementById("msgs");
    if (el === observedBox && msgs === observedMsgs) return;
    ro.disconnect();
    observedBox = el || null;
    observedMsgs = msgs || null;
    if (observedBox) ro.observe(observedBox);
    if (observedMsgs) ro.observe(observedMsgs);
  }
  function box() {
    var el = document.querySelector(".ch-body");
    if (el !== lastBox) {
      lastBox = el;
      lastTop = el ? el.scrollTop : 0;
    }
    observeLayout(el);
    return el;
  }
  function scroll() {
    var el = box();
    if (!el || !stick) return;
    el.scrollTop = el.scrollHeight;
    lastTop = el.scrollTop;
  }
  var scrollQueued = false;
  function scrollSoon() {
    if (scrollQueued) return;
    scrollQueued = true;
    requestAnimationFrame(function () {
      scrollQueued = false;
      scroll();
    });
  }
  function nearBottom(el) {
    return el.scrollHeight - el.scrollTop - el.clientHeight < 64;
  }
  document.addEventListener("scroll", function (ev) {
    var t = ev.target;
    if (t !== document && !(t && t.classList && t.classList.contains("ch-body"))) return;
    var el = t === document ? box() : t;
    if (!el) return;
    if (el !== lastBox) {
      lastBox = el;
      lastTop = el.scrollTop;
    }
    var cur = el.scrollTop;
    var prev = lastTop;
    lastTop = cur;
    if (nearBottom(el)) {
      stick = true;
    } else if (cur < prev) {
      // Only unstick when the user scrolls upward away from the bottom.
      // A delayed scroll event after programmatic scrolling can observe a
      // taller scrollHeight from newly arrived SSE content without the user
      // having moved up.
      stick = false;
    }
  }, { capture: true, passive: true });
  function pinRetry() {
    var el = box();
    var btns = el && el.querySelectorAll(".calm button, .errbox button");
    var btn = btns && btns.length ? btns[btns.length - 1] : null;
    if (!el || !btn) return;
    var a = el.getBoundingClientRect();
    var b = btn.getBoundingClientRect();
    var delta = 0;
    if (b.bottom > a.bottom) delta = Math.ceil(b.bottom - a.bottom);
    else if (b.top < a.top) delta = -Math.ceil(a.top - b.top);
    if (delta !== 0) {
      el.scrollTop += delta;
      lastTop = el.scrollTop;
    }
  }
  function settle() {
    scroll();
    pinRetry();
    requestAnimationFrame(function () {
      pinRetry();
      requestAnimationFrame(pinRetry);
    });
  }
  function swapTarget(ev) {
    var d = ev.detail;
    return (d && (d.target || d.elt)) || ev.target || null;
  }
  function updateSeq(bubble, id) {
    if (!bubble || !id) return;
    bubble.setAttribute("data-seq", id);
    // A plain id is frame 0. Keep the dot so a reconnect does not skip the rest of the batch.
    var resume = id.indexOf(".") >= 0 ? id : id + ".0";
    bubble.setAttribute("sse-connect", "/runs/" + bubble.id.slice(4) + "/events?after=" + resume);
  }
  document.addEventListener("htmx:sseMessage", function (ev) {
    var t = ev.target, d = ev.detail || {}, id = d.lastEventId || (d.event && d.event.lastEventId) || "";
    var bubble = t && t.closest ? t.closest(".pending") : null;
    updateSeq(bubble, id);
    if (d.type === "fail") settle();
    else if ((t && t.closest && t.closest("#msgs")) || d.type === "done") scrollSoon();
  });
  document.addEventListener("htmx:afterSettle", function (ev) {
    var t = swapTarget(ev);
    if (t && t.closest && t.closest(".pending")) return;
    if (t && (t.id === "msgs" || t.id === "stage" || (t.classList && (t.classList.contains("fail-slot") || t.classList.contains("errbox") || t.classList.contains("calm"))))) {
      pinRetry();
    }
  });
  document.addEventListener("htmx:afterSwap", function (ev) {
    var t = swapTarget(ev);
    if (!t) return;
    if (t.id === "stage") {
      stick = true;
      lastBox = null;
      scroll();
      scrollSoon();
      return;
    }
    // A live reply swaps several nodes per batch. Scroll once for the frame.
    if (t.id === "msgs" || t.id === "group-feed" || (t.classList && t.classList.contains("errbox"))) settle();
    else if (t.closest && t.closest("#msgs")) scrollSoon();
  });
  document.addEventListener("htmx:afterRequest", function (ev) {
    var elt = ev.detail && ev.detail.elt;
    if (elt && elt.id === "composer" && ev.detail.successful) {
      stick = true;
      scroll();
      scrollSoon();
    }
  });
  function reconnectNode() {
    var tpl = document.getElementById("act-reconnect");
    return tpl && tpl.content ? tpl.content.querySelector(".act") : null;
  }
  function showReconnect() {
    var bar = document.getElementById("netbar");
    if (bar) bar.hidden = false;
    var sample = reconnectNode();
    var acts = document.querySelectorAll(".pending .act-hold");
    for (var i = 0; i < acts.length; i++) {
      if (!acts[i].hasAttribute("data-hold")) {
        acts[i].setAttribute("data-hold", acts[i].hidden ? "1" : "0");
      }
      acts[i].hidden = false;
      var act = acts[i].querySelector(".act");
      if (act && sample && !act.getAttribute("data-prev")) {
        act.setAttribute("data-prev", act.innerHTML);
        act.innerHTML = sample.innerHTML;
      }
    }
    var sub = document.querySelector(".ag.on .sub");
    if (sub && sample && !sub.getAttribute("data-prev")) {
      sub.setAttribute("data-prev", sub.innerHTML);
      sub.classList.add("act-sub");
      sub.innerHTML = sample.querySelector(".actico").outerHTML.replace("actico", "actico sm") + "<span>Reconnecting</span>";
    }
  }
  function clearReconnect() {
    var bar = document.getElementById("netbar");
    if (bar) bar.hidden = true;
    var acts = document.querySelectorAll(".pending .act");
    for (var i = 0; i < acts.length; i++) {
      var prev = acts[i].getAttribute("data-prev");
      if (prev) {
        acts[i].innerHTML = prev;
        acts[i].removeAttribute("data-prev");
        // The label swap target lives inside the row. Restoring the saved
        // markup has to bind that target again.
        if (window.htmx) htmx.process(acts[i]);
      }
    }
    var sub = document.querySelector(".ag.on .sub");
    if (sub && sub.getAttribute("data-prev")) {
      sub.innerHTML = sub.getAttribute("data-prev");
      sub.removeAttribute("data-prev");
    }
    var holds = document.querySelectorAll(".pending .act-hold");
    for (var h = 0; h < holds.length; h++) {
      if (holds[h].getAttribute("data-hold") === "1") holds[h].hidden = true;
      holds[h].removeAttribute("data-hold");
    }
  }
  document.addEventListener("htmx:sseError", function (ev) {
    var t = ev.target;
    if (t && t.closest && t.closest(".pending")) showReconnect();
  });
  document.addEventListener("htmx:sseOpen", function (ev) {
    var t = ev.target;
    var bubble = t && t.closest ? t.closest(".pending") : null;
    if (!bubble) return;
    clearReconnect();
    var src = ev.detail && ev.detail.source;
    if (src && !src.__castbotTextBound) {
      src.__castbotTextBound = true;
      src.addEventListener("text", function (e) {
        if (!document.body.contains(bubble)) return;
        updateSeq(bubble, e.lastEventId || "");
        var sink = bubble.querySelector(".stream");
        if (sink && e.data) sink.appendChild(document.createTextNode(e.data));
      });
    }
  });
  document.addEventListener("click", function (ev) {
    var b = ev.target && ev.target.closest && ev.target.closest("#netbar-retry");
    if (b) window.location.reload();
  });
  scroll();
  scrollSoon();
  window.addEventListener("load", scroll);
  if (document.fonts && document.fonts.ready) {
    document.fonts.ready.then(scrollSoon);
  }
})();
