// Unbox: パスキー（WebAuthn）の登録とログインだけを行う最小限のスクリプト。
"use strict";

(function () {
  const b64uToBuf = (s) => {
    s = s.replace(/-/g, "+").replace(/_/g, "/");
    while (s.length % 4) s += "=";
    const bin = atob(s);
    const out = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
    return out.buffer;
  };
  const bufToB64u = (buf) => {
    const bytes = new Uint8Array(buf);
    let bin = "";
    for (let i = 0; i < bytes.length; i++) bin += String.fromCharCode(bytes[i]);
    return btoa(bin).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
  };

  const status = (msg, isError) => {
    const el = document.getElementById("status");
    if (!el) return;
    el.textContent = msg;
    el.classList.toggle("error", !!isError);
  };

  async function post(url, body) {
    const res = await fetch(url, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body || {}),
      credentials: "same-origin",
    });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data.error || "エラー (" + res.status + ")");
    return data;
  }

  async function login(btn) {
    btn.disabled = true;
    status("パスキーを確認しています…");
    try {
      const begin = await post("/auth/login/begin");
      const pk = begin.options.publicKey;
      pk.challenge = b64uToBuf(pk.challenge);
      (pk.allowCredentials || []).forEach((c) => (c.id = b64uToBuf(c.id)));
      const cred = await navigator.credentials.get({ publicKey: pk });
      await post("/auth/login/finish?flow=" + encodeURIComponent(begin.flow), {
        id: cred.id,
        rawId: bufToB64u(cred.rawId),
        type: cred.type,
        response: {
          authenticatorData: bufToB64u(cred.response.authenticatorData),
          clientDataJSON: bufToB64u(cred.response.clientDataJSON),
          signature: bufToB64u(cred.response.signature),
          userHandle: cred.response.userHandle ? bufToB64u(cred.response.userHandle) : null,
        },
        clientExtensionResults: cred.getClientExtensionResults(),
      });
      const next = btn.dataset.next || "/";
      location.href = next.startsWith("/") && !next.startsWith("//") ? next : "/";
    } catch (e) {
      status(e.name === "NotAllowedError" ? "キャンセルされました。" : e.message, true);
      btn.disabled = false;
    }
  }

  async function enroll(btn) {
    const token = location.hash.replace(/^#/, "");
    if (!token) {
      status("登録用の URL が正しくありません。unbox passkey enroll で発行した URL を開いてください。", true);
      return;
    }
    btn.disabled = true;
    status("パスキーを作成しています…");
    try {
      const begin = await post("/auth/register/begin", { token: token });
      const pk = begin.options.publicKey;
      pk.challenge = b64uToBuf(pk.challenge);
      pk.user.id = b64uToBuf(pk.user.id);
      (pk.excludeCredentials || []).forEach((c) => (c.id = b64uToBuf(c.id)));
      const cred = await navigator.credentials.create({ publicKey: pk });
      await post("/auth/register/finish?flow=" + encodeURIComponent(begin.flow), {
        id: cred.id,
        rawId: bufToB64u(cred.rawId),
        type: cred.type,
        response: {
          attestationObject: bufToB64u(cred.response.attestationObject),
          clientDataJSON: bufToB64u(cred.response.clientDataJSON),
          transports: cred.response.getTransports ? cred.response.getTransports() : [],
        },
        clientExtensionResults: cred.getClientExtensionResults(),
      });
      history.replaceState(null, "", "/enroll");
      status("登録しました。");
      location.href = "/";
    } catch (e) {
      status(e.name === "InvalidStateError" ? "この端末のパスキーはすでに登録されています。" :
             e.name === "NotAllowedError" ? "キャンセルされました。" : e.message, true);
      btn.disabled = false;
    }
  }

  document.addEventListener("DOMContentLoaded", () => {
    const l = document.getElementById("login");
    if (l) l.addEventListener("click", () => login(l));
    const r = document.getElementById("enroll");
    if (r) r.addEventListener("click", () => enroll(r));
    if ((l || r) && !window.PublicKeyCredential) {
      status("このブラウザはパスキーに対応していません。", true);
    }
    if ("serviceWorker" in navigator) {
      navigator.serviceWorker.register("/sw.js").catch(() => {});
    }
  });
})();
