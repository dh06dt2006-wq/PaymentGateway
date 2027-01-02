'use strict';
// Mua hàng qua cửa sổ bật lên trong Chromium, với core thật và cổng giả lập. Chạy bằng scripts/test-popup.sh.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { chromium } = require(process.env.PLAYWRIGHT ?? 'playwright');

const [first, second] = process.argv.slice(2);
const core = new URL(first).origin;
const errors = [];
const shots = process.env.SHOTS;
// CSP chặt của một cửa hàng cẩn thận: cửa sổ vẫn phải chạy và có đủ kiểu dáng.
const csp = `default-src 'none'; script-src ${core}; frame-src ${core}`;
const shop = `<!doctype html><meta name=viewport content="width=device-width"><title>Cửa hàng</title><h1>Giỏ hàng</h1>
<a id=pay href="${first}" data-paymentgateway><b>Thanh toán</b></a> <a id=plain href="#x">Khác</a><script src="${core}/pay/checkout.js" defer></script>`;

(async () => {
  // Cửa hàng ở https còn core thử ở 127.0.0.1; ngoài đời core có tên miền thật nên không gặp rào này.
  const browser = await chromium.launch({ channel: process.env.BROWSER_CHANNEL, args: ['--disable-features=LocalNetworkAccessChecks'] });
  const context = await browser.newContext({ viewport: { width: 1000, height: 800 }, deviceScaleFactor: 1 });
  await context.route('https://shop.example/**', (r) => r.fulfill({ contentType: 'text/html; charset=utf-8', headers: { 'Content-Security-Policy': csp }, body: shop }));
  const page = await context.newPage();
  page.setDefaultTimeout(8000);

  page.on('pageerror', (e) => errors.push(e.message));
  page.on('console', (m) => m.type() === 'error' && errors.push(m.text()));
  await page.coverage.startJSCoverage();
  await page.goto('https://shop.example/gio');
  await page.evaluate(() => {
    window.timesClosed = 0;
    document.addEventListener('paymentgateway:close', () => window.timesClosed++);
  });

  // Địa chỉ lạ thì không mở.
  for (const bad of ['https://evil.example/', 'javascript:alert(1)', 'http://core.example/pay/pay_1', `${core}/admin/`]) {
    assert.ok(await page.evaluate((u) => { try { window.PaymentGateway.open(u); return false; } catch (e) { return e.message.includes('checkout_url'); } }, bad), bad);
  }
  assert.equal(await page.locator('dialog').count(), 0);
  await page.evaluate(() => document.dispatchEvent(new MouseEvent('click'))); // đích không phải phần tử
  await page.click('#plain');

  // Ctrl + bấm là ý khách muốn mở tab mới.
  const [tab] = await Promise.all([context.waitForEvent('page'), page.click('#pay', { modifiers: ['ControlOrMeta'] })]);
  assert.equal(tab.url().split('?')[0], first);
  await tab.close();
  assert.equal(await page.locator('dialog').count(), 0);

  await page.click('#pay b');
  const dialog = page.locator('dialog');
  const frame = page.frameLocator('dialog iframe');
  await frame.getByText('Chọn cách thanh toán').waitFor();
  if (shots) await page.screenshot({ path: `${shots}/popup.png` });
  await page.keyboard.press('Escape');
  await dialog.waitFor({ state: 'detached' });
  assert.equal(await page.evaluate(() => window.timesClosed), 1);

  // Chọn cổng: trang của cổng ở tab khác, cửa hàng vẫn nguyên chỗ.
  await page.click('#pay');
  const [gateway] = await Promise.all([context.waitForEvent('page'), frame.locator('button[name=channel]').first().click()]);
  await gateway.waitForLoadState();
  assert.match(gateway.url(), /\/mock\/pay\//);
  assert.equal(await gateway.evaluate(() => window.opener), null);
  await gateway.locator('button[value=paid]').click();
  await gateway.getByText('Đã thanh toán').waitFor();
  assert.ok(gateway.url().startsWith(core), 'tab của cổng không mở lại cửa hàng');
  await gateway.close();
  assert.ok(page.url().startsWith('https://shop.example/gio'));
  await page.bringToFront();
  await page.evaluate(() => {
    window.dispatchEvent(new Event('focus'));
    Object.defineProperty(document, 'visibilityState', { value: 'hidden' }); // tab đang khuất thì không tải lại
    document.dispatchEvent(new Event('visibilitychange'));
  });
  await frame.getByText('Đã thanh toán').waitFor();
  if (shots) await page.screenshot({ path: `${shots}/popup-paid.png` });
  await dialog.getByRole('button', { name: 'Đóng' }).click();
  await dialog.waitFor({ state: 'detached' });
  assert.equal(await page.evaluate(() => window.timesClosed), 2);

  // Gọi bằng hàm, rồi bấm Quay về: cả trang mới chuyển.
  await page.evaluate((u) => window.PaymentGateway.open(u), second);
  await page.keyboard.press('Escape');
  await dialog.waitFor({ state: 'detached' });
  await page.evaluate((u) => window.PaymentGateway.open(u), first);

  // Lấy số liệu trước khi cả trang chuyển đi.
  const entries = (await page.coverage.stopJSCoverage()).filter((e) => e.url.endsWith('/pay/checkout.js'));
  const source = fs.readFileSync(path.join(__dirname, '../../internal/web/checkout.js'), 'utf8');
  const run = new Uint8Array(source.length);
  for (const e of entries) {
    const once = new Uint8Array(source.length); // khoảng trong cùng ghi đè khoảng ngoài
    for (const r of e.functions.flatMap((f) => f.ranges)) once.fill(r.count ? 1 : 0, r.startOffset, r.endOffset);
    once.forEach((x, i) => (run[i] |= x));
  }
  const missed = [...source].filter((c, i) => !run[i] && c.trim()).join('');
  await Promise.all([page.waitForURL(/\/xong\?/), frame.getByRole('link', { name: 'Quay về' }).click()]);
  assert.equal(missed, '', 'checkout.js chưa được thử hết');
  assert.deepEqual(errors, []);
  await browser.close();
  console.log('đạt: cửa sổ thanh toán, phủ 100% checkout.js');
})().catch((e) => {
  console.error(errors);
  console.error(e);
  process.exit(1);
});
