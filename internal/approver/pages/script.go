package pages

// script is the one inline script every page carries. It only wires buttons
// that exist on the page: approve (which also confirms the sending account) and deny, passkey registration
// and the queue sign-in, and swaps the account's letter for its logo. It never
// builds markup from server data.
const script = `
(function () {
  "use strict";
  var $ = function (id) { return document.getElementById(id); };
  var statusEl = $("status");
  function say(msg, bad) {
    if (!statusEl) return;
    statusEl.textContent = msg;
    statusEl.className = "status" + (bad ? " error" : "");
  }
  function b2u(buf) {
    var s = "", b = new Uint8Array(buf);
    for (var i = 0; i < b.length; i++) s += String.fromCharCode(b[i]);
    return btoa(s).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
  }
  function u2b(s) {
    s = s.replace(/-/g, "+").replace(/_/g, "/");
    while (s.length % 4) s += "=";
    var r = atob(s), a = new Uint8Array(r.length);
    for (var i = 0; i < r.length; i++) a[i] = r.charCodeAt(i);
    return a.buffer;
  }
  function send(url, body) {
    return fetch(url, {
      method: "POST", credentials: "same-origin",
      headers: { "Content-Type": "application/json" }, body: JSON.stringify(body || {})
    }).then(function (r) {
      return r.json().catch(function () { return {}; }).then(function (j) {
        if (!r.ok) throw new Error(j.message || j.error || ("HTTP " + r.status));
        return j;
      });
    });
  }
  function decodeKey(pk) {
    pk.challenge = u2b(pk.challenge);
    if (pk.user && pk.user.id) pk.user.id = u2b(pk.user.id);
    ["allowCredentials", "excludeCredentials"].forEach(function (k) {
      if (pk[k]) pk[k].forEach(function (c) { c.id = u2b(c.id); });
    });
    return pk;
  }
  function assertion(c) {
    var r = c.response;
    return {
      id: c.id, rawId: b2u(c.rawId), type: c.type,
      response: {
        clientDataJSON: b2u(r.clientDataJSON), authenticatorData: b2u(r.authenticatorData),
        signature: b2u(r.signature), userHandle: r.userHandle ? b2u(r.userHandle) : undefined
      },
      authenticatorAttachment: c.authenticatorAttachment || undefined,
      clientExtensionResults: c.getClientExtensionResults()
    };
  }
  function attestation(c) {
    var r = c.response;
    return {
      id: c.id, rawId: b2u(c.rawId), type: c.type,
      response: {
        clientDataJSON: b2u(r.clientDataJSON), attestationObject: b2u(r.attestationObject),
        transports: r.getTransports ? r.getTransports() : []
      },
      authenticatorAttachment: c.authenticatorAttachment || undefined,
      clientExtensionResults: c.getClientExtensionResults()
    };
  }
  function busy(on) {
    document.querySelectorAll("button").forEach(function (b) { b.disabled = on; });
  }
  var base = location.pathname.replace(/\/+$/, "");

  function ceremony(beginURL, finishURL, beginBody, getter, encode, done) {
    busy(true);
    say("Waiting for your passkey...");
    send(beginURL, beginBody).then(function (j) {
      return getter(decodeKey(j.publicKey));
    }).then(function (c) {
      return send(finishURL, encode(c));
    }).then(done).catch(function (e) {
      say(e && e.message ? e.message : "That did not work.", true);
      busy(false);
    });
  }
  function get(pk) { return navigator.credentials.get({ publicKey: pk }); }
  function create(pk) { return navigator.credentials.create({ publicKey: pk }); }
  function reload() { location.reload(); }
  var main = $("main"), cont = main && main.dataset.continue;
  function approvedNext() { if (cont) { location.replace(cont); } else { reload(); } }
  if (cont && !$("approve")) location.replace(cont);

  // What the owner is deciding on is what the page rendered from the
  // ApprovalView: the request and, for a batch, each message, each with its
  // payload_sha256, and the sending account shown. The server refuses the
  // decision if any of it no longer matches the live request.
  function rendered() {
    var items = [];
    if (main && main.dataset.id) items.push({ id: main.dataset.id, payload_sha256: main.dataset.sha });
    document.querySelectorAll(".batch-item[data-id]").forEach(function (el) {
      items.push({ id: el.dataset.id, payload_sha256: el.dataset.sha });
    });
    return items;
  }
  function decide(action) {
    var drops = [];
    document.querySelectorAll('input[name="drop-item"]').forEach(function (i) { if (!i.checked) drops.push(i.value); });
    var body = { action: action, drop: drops, items: rendered() };
    if (action === "approve" && main && main.dataset.from) body.confirm_from = [main.dataset.from];
    ceremony(base + "/begin", base + "/finish", body, get, assertion, action === "approve" ? approvedNext : reload);
  }
  // After an approved send the page follows what happens to it: it asks
  // /state again after Retry-After (5 s when absent) until the send is sent,
  // failed, uncertain, expired or would_send (a dry run), and only ever writes fixed text. An answer without an
  // execution (a 500 {"error":"internal"}, a dropped connection) is transient:
  // it backs off, 5 s doubling to 60 s, and asks again. Only a 404 ends it.
  var ex = $("execution");
  if (ex && ex.dataset.poll) {
    var words = {
      waiting_for_agent: "Approved. Sending now...",
      waiting_for_enable: "Waiting for sending to be enabled.",
      sending: "Sending...",
      sent: "Sent.",
      failed: "The send failed. Ask Claude what happened.",
      uncertain: "The send may have gone out. Check your Sent folder before anything else. It will not be retried.",
      would_send: "Sending is in dry-run mode (email.send.live is off), so nothing was sent.",
      expired: "The approval expired before it was sent. Ask Claude to request the send again.",
      partial: "Some messages went out and some did not.",
      retrying: "Not sent yet. It will be tried again shortly."
    };
    // Keep this list equal to ExecTerminal in state.go (a test holds them to it).
    var terminal = { sent: 1, failed: 1, uncertain: 1, would_send: 1, expired: 1, partial: 1 };
    var misses = 0;
    var poll = function () {
      fetch(base + "/state", { credentials: "same-origin", cache: "no-store" }).then(function (r) {
        var wait = parseInt(r.headers.get("Retry-After"), 10);
        if (r.status === 404) return { stop: true };
        return r.json().then(function (j) { return { j: j, wait: wait, ok: r.ok }; });
      }).then(function (x) {
        if (x.stop) return;
        // A request that left approved (denied, expired) has nothing to follow.
        if (x.ok && x.j.state && x.j.state !== "approved" && x.j.state !== "consumed") return;
        var e = x.ok && x.j.execution;
        if (!e || !words[e]) throw new Error("no execution");
        misses = 0;
        ex.textContent = words[e];
        if (e === "partial") {
          var n = function (k) { return parseInt(x.j[k], 10) || 0; };
          ex.textContent = n("sent") + " sent, " + n("dry_run") + " dry-run (live sending is off), " + n("not_sent") + " not sent. Nothing else is pending.";
        }
        if (terminal[e]) return;
        setTimeout(poll, (x.wait > 0 ? x.wait : 5) * 1000);
      }).catch(function () {
        misses++;
        var backoff = Math.min(5 * Math.pow(2, misses - 1), 60);
        setTimeout(poll, backoff * 1000);
      });
    };
    poll();
  }
  // The letter stays until the logo has really arrived, so a logo that was
  // removed or cannot load leaves the page as it was.
  var logo = $("logo");
  if (logo) {
    var showLogo = function () { if (logo.naturalWidth) logo.parentNode.className += " has-logo"; };
    if (logo.complete) showLogo(); else logo.addEventListener("load", showLogo);
  }

  var ap = $("approve"), dn = $("deny");
  if (ap) ap.addEventListener("click", function () { decide("approve"); });
  if (dn) dn.addEventListener("click", function () { decide("deny"); });

  var reg = $("register");
  if (reg) reg.addEventListener("click", function () {
    ceremony(base + "/begin", base + "/finish", {}, create, attestation, function () {
      say("Passkey saved. You can close this page.");
    });
  });

  // Sign out and Retry post the same request. Either way the server decides what
  // the page shows next (signed out, or the unfinished notice with Retry), so
  // the answer is a reload, never a local guess.
  ["signout", "signout-retry"].forEach(function (id) {
    var b = $(id);
    if (b) b.addEventListener("click", function () {
      b.disabled = true;
      send("/approve/queue/signout", {}).then(reload, reload);
    });
  });

  var login = $("login");
  if (login) login.addEventListener("click", function () {
    ceremony("/approve/queue/login/begin", "/approve/queue/login/finish", {}, get, assertion, reload);
  });
})();
`
