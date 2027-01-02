'use strict';
// Gọi passkey của trình duyệt rồi gửi kết quả bằng chính form, máy chủ kiểm tra. Không có gì bí mật đi qua đây.
(() => {
  const decode = (s) => Uint8Array.from(atob(s.replace(/-/g, '+').replace(/_/g, '/')), (c) => c.charCodeAt(0));
  const encode = (b) => btoa(String.fromCharCode(...new Uint8Array(b))).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
  const form = document.querySelector('form[data-passkey]');
  const note = form.querySelector('[role=alert]');
  const { passkey, site, challenge, user, keys, email } = form.dataset;
  const known = keys.split(' ').filter(Boolean).map((k) => ({ type: 'public-key', id: decode(k) }));
  const messages = {
    NotAllowedError: 'Bạn đã huỷ, hết giờ chờ, hoặc thiết bị này không có passkey của tài khoản.',
    InvalidStateError: 'Thiết bị này đã có passkey của tài khoản.',
    SecurityError: `Passkey chỉ dùng được khi mở trang quản trị ở ${site}.`,
  };

  async function ask() {
    const common = { challenge: decode(challenge), timeout: 120000 };
    if (passkey === 'get') {
      const c = await navigator.credentials.get({ publicKey: { ...common, rpId: site, allowCredentials: known, userVerification: 'required' } });
      return { id: c.rawId, client: c.response.clientDataJSON, auth: c.response.authenticatorData, signature: c.response.signature };
    }
    const c = await navigator.credentials.create({
      publicKey: {
        ...common,
        rp: { id: site, name: 'PaymentGateway' },
        user: { id: decode(user), name: email, displayName: email },
        pubKeyCredParams: [-7, -8, -257].map((alg) => ({ type: 'public-key', alg })),
        excludeCredentials: known,
        authenticatorSelection: { residentKey: 'preferred', userVerification: 'required' },
      },
    });
    return { id: c.rawId, client: c.response.clientDataJSON, auth: c.response.getAuthenticatorData(), public: c.response.getPublicKey() };
  }

  form.addEventListener('submit', async (e) => {
    e.preventDefault();
    note.hidden = true;
    try {
      for (const [name, value] of Object.entries(await ask())) {
        form.append(Object.assign(document.createElement('input'), { type: 'hidden', name, value: encode(value) }));
      }
      form.submit();
    } catch (err) {
      note.textContent = messages[err.name] ?? 'Trình duyệt này không dùng passkey được.';
      note.hidden = false;
    }
  });
})();
