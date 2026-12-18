// e-AmuseLink management page. Works without this script, except signing in from the access link and live updates.
"use strict";
(function () {
  // Signing in: the access code is in the link's fragment, which the browser never sends. Take it out of the
  // address bar and history entry, then send it in the form.
  var login = document.getElementById("login");
  if (location.hash.length > 1) {
    var code = location.hash.slice(1);
    history.replaceState(null, "", location.pathname + location.search);
    if (login) {
      login.elements.code.value = code;
      login.submit();
      return;
    }
  }

  // A form is sent once: its button is disabled while the request is under way.
  document.addEventListener("submit", function (e) {
    var form = e.target;
    if (form.dataset.sent) { e.preventDefault(); return; }
    form.dataset.sent = "1";
    var button = form.querySelector("button[type=submit]");
    if (button) { button.disabled = true; }
  });
  // A page shown again from the back/forward cache would keep disabled buttons; reload it instead.
  window.addEventListener("pageshow", function (e) { if (e.persisted) { location.reload(); } });

  function get(url, then) {
    fetch(url, { credentials: "same-origin", cache: "no-store" }).then(function (r) {
      if (r.status === 401) { location.href = "/login"; return null; }
      if (!r.ok) { throw new Error(r.status); }
      return r.json();
    }).then(function (data) { if (data) { then(data); } }, function () { then(null); });
  }

  // Overview: the status every 5 seconds.
  var status = document.getElementById("status");
  if (status) {
    var field = function (name) { return status.querySelector("[data-field=" + name + "]"); };
    setInterval(function () {
      get("/api/status", function (s) {
        if (!s) { field("busy").textContent = "e-AmuseLink is not answering."; return; }
        ["address", "servicesHost", "requests", "failures", "cabinets", "schema"].forEach(function (k) {
          field(k).textContent = s[k];
        });
        field("uptime").textContent = s.uptime || "—";
        var badge = field("stateText");
        badge.textContent = s.stateText;
        badge.className = "badge state-" + s.state;
        field("busy").textContent = s.busy ? "Working: " + s.busy + "…" : "";
        var list = field("warnings");
        list.textContent = "";
        s.warnings.forEach(function (w) {
          var li = document.createElement("li");
          li.textContent = w;
          list.appendChild(li);
        });
        status.querySelectorAll("[data-enable]").forEach(function (b) {
          if (!b.form.dataset.sent) { b.disabled = !s[b.dataset.enable]; }
        });
      });
    }, 5000);
  }

  // Overview: the gameplay section, loaded once after the page and again on request. It is an HTML fragment that
  // the server prepared with its templates, which escape everything stored; it reads the database, so it is not
  // part of the status polled every 5 seconds.
  var gameplay = document.getElementById("gameplay");
  if (gameplay) {
    var content = gameplay.querySelector("[data-field=content]");
    var again = gameplay.querySelector("[data-field=refresh]");
    var load = function () {
      again.disabled = true;
      fetch(gameplay.dataset.fragment, { credentials: "same-origin", cache: "no-store" }).then(function (r) {
        if (r.status === 401) { location.href = "/login"; return null; }
        if (!r.ok) { throw new Error(r.status); }
        return r.text();
      }).then(function (html) {
        if (html !== null) { content.innerHTML = html; }
      }, function () {
        content.textContent = "The records could not be counted just now.";
      }).then(function () { again.hidden = false; again.disabled = false; });
    };
    again.addEventListener("click", load);
    load();
  }

  // Logs: newest lines in view, and refreshed every 5 seconds while "Refresh" is ticked.
  var log = document.getElementById("log");
  if (log) {
    log.scrollTop = log.scrollHeight;
    var follow = document.getElementById("follow");
    var filters = document.getElementById("log-filters");
    var timer = null;
    follow.addEventListener("change", function () {
      if (timer) { clearInterval(timer); timer = null; }
      if (!follow.checked) { return; }
      timer = setInterval(function () {
        var query = new URLSearchParams(new FormData(filters)).toString();
        get("/api/logs?" + query, function (d) {
          if (!d) { return; }
          var atEnd = log.scrollTop + log.clientHeight >= log.scrollHeight - 8;
          log.textContent = d.lines.length ? d.lines.join("\n") + "\n" : "No matching lines.";
          if (atEnd) { log.scrollTop = log.scrollHeight; }
        });
      }, 5000);
    });
  }
})();
