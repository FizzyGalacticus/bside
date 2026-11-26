// Shared session state and navigation helpers.
import { api } from './api.js';

export const state = { config: null, me: null };

export function go(hash) {
  if (location.hash === hash) window.dispatchEvent(new HashChangeEvent('hashchange'));
  else location.hash = hash;
}

export async function refreshMe() {
  state.config = await api.get('/config');
  state.me = state.config.me;
  window.dispatchEvent(new CustomEvent('bside:auth'));
  return state.me;
}

// ---------- Web Push ----------

function urlBase64ToUint8Array(base64) {
  const padding = '='.repeat((4 - (base64.length % 4)) % 4);
  const raw = atob((base64 + padding).replace(/-/g, '+').replace(/_/g, '/'));
  return Uint8Array.from(raw, (c) => c.charCodeAt(0));
}

export const push = {
  supported: () => 'serviceWorker' in navigator && 'PushManager' in window && 'Notification' in window,
  secure: () => window.isSecureContext,

  async registration() {
    return navigator.serviceWorker.register('/sw.js', { scope: '/' });
  },

  async status() {
    if (!this.supported()) return 'unsupported';
    if (!this.secure()) return 'insecure';
    if (Notification.permission === 'denied') return 'denied';
    const reg = await navigator.serviceWorker.getRegistration('/');
    const sub = await reg?.pushManager.getSubscription();
    return sub ? 'enabled' : 'off';
  },

  async enable() {
    const permission = await Notification.requestPermission();
    if (permission !== 'granted') throw new Error('Notifications are blocked. Allow them in your browser settings for this site.');
    const reg = await this.registration();
    await navigator.serviceWorker.ready;
    let sub = await reg.pushManager.getSubscription();
    if (!sub) {
      sub = await reg.pushManager.subscribe({
        userVisibleOnly: true,
        applicationServerKey: urlBase64ToUint8Array(state.config.vapidPublicKey),
      });
    }
    await api.post('/push/subscribe', sub.toJSON());
  },

  async disable() {
    const reg = await navigator.serviceWorker.getRegistration('/');
    const sub = await reg?.pushManager.getSubscription();
    if (!sub) return;
    await api.post('/push/unsubscribe', { endpoint: sub.endpoint }).catch(() => {});
    await sub.unsubscribe();
  },

  // Keep the server's copy fresh (subscriptions can rotate).
  async resync() {
    if (!this.supported() || !this.secure() || Notification.permission !== 'granted') return;
    const reg = await this.registration();
    const sub = await reg.pushManager.getSubscription();
    if (sub) await api.post('/push/subscribe', sub.toJSON()).catch(() => {});
  },
};
