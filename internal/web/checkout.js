// Mở trang thanh toán trong một cửa sổ ngay trên trang của bạn.
//
//   <script src="https://core-của-bạn/pay/checkout.js" defer></script>
//   <a href="{checkout_url}" data-paymentgateway>Thanh toán</a>
//
// hoặc PaymentGateway.open(checkoutUrl, { onClose: () => hỏi máy chủ của bạn xem đơn đã trả chưa }).
//
// Đoạn này không có khoá nào và không biết khách đã trả hay chưa. Chỉ máy chủ của bạn biết, qua webhook và API.
(() => {
  'use strict';

  const style = (el, css) => Object.assign(el.style, css); // qua CSSOM nên không vướng CSP style-src của trang

  function open(checkoutUrl, { onClose } = {}) {
    const url = new URL(checkoutUrl, location.href);
    const local = ['localhost', '127.0.0.1'].includes(url.hostname);
    if (!(url.protocol === 'https:' || (url.protocol === 'http:' && local)) || !/^\/pay\/pay_[\w-]+$/.test(url.pathname)) {
      throw new TypeError('cần checkout_url mà API tạo thanh toán trả về');
    }
    const whole = url.origin + url.pathname;

    const frame = document.createElement('iframe');
    frame.title = 'Thanh toán';
    frame.src = `${whole}?embed=popup`;
    style(frame, { display: 'block', width: '100%', height: 'min(34rem, calc(100dvh - 7rem))', border: '0' });

    const other = document.createElement('a');
    other.href = whole;
    other.textContent = 'Mở ở trang riêng';
    const close = document.createElement('button');
    close.type = 'button';
    close.textContent = 'Đóng';
    style(close, { font: 'inherit', color: 'inherit', background: 'none', border: '0', padding: '.4rem 0', cursor: 'pointer' });
    const bar = document.createElement('div');
    style(bar, { display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: '1rem', padding: '.5rem 1.25rem', font: '16px/1.5 system-ui, sans-serif' });
    bar.append(other, close);

    const dialog = document.createElement('dialog');
    dialog.setAttribute('aria-label', 'Thanh toán');
    style(dialog, { width: 'min(27rem, calc(100vw - 2rem))', maxWidth: 'none', maxHeight: 'none', padding: '0', border: '0', borderRadius: '10px', overflow: 'hidden', colorScheme: 'light dark' });
    dialog.append(bar, frame);

    // Khách trả ở tab khác rồi quay lại: tải lại khung để hiện kết quả mới nhất.
    const back = () => {
      if (document.visibilityState === 'visible') frame.src = `${whole}?embed=popup`;
    };
    document.addEventListener('visibilitychange', back);
    window.addEventListener('focus', back);
    close.addEventListener('click', () => dialog.close());
    dialog.addEventListener('close', () => {
      document.removeEventListener('visibilitychange', back);
      window.removeEventListener('focus', back);
      dialog.remove();
      onClose?.();
    });

    document.body.append(dialog);
    dialog.showModal();
  }

  document.addEventListener('click', (e) => {
    const a = e.target.closest?.('a[data-paymentgateway]');
    if (!a || e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey) return; // muốn mở tab mới thì để trình duyệt làm
    open(a.href, { onClose: () => a.dispatchEvent(new CustomEvent('paymentgateway:close', { bubbles: true })) });
    e.preventDefault(); // chỉ chặn khi cửa sổ đã mở được
  });

  window.PaymentGateway = Object.freeze({ open });
})();
