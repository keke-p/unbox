// Unbox の Service Worker。PWA としてインストールできるようにするためのもの。
// メールの内容はキャッシュしない（端末に残さない）。Web Push の受信は段階4で追加する。
"use strict";
self.addEventListener("install", () => self.skipWaiting());
self.addEventListener("activate", (e) => e.waitUntil(self.clients.claim()));
