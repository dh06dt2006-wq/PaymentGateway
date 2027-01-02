'use strict';
// Thêm và dùng passkey trong Chromium với khoá ảo, trang quản trị thật. Chạy bằng scripts/test-browser.sh.
const assert = require('node:assert/strict');
const { chromium } = require(process.env.PLAYWRIGHT ?? 'playwright');
const missed = require('./missed');

const [base, email, password, recovery1, recovery2] = process.argv.slice(2);
const shots = process.env.SHOTS;
const errors = [];

(async () => {
  const browser = await chromium.launch({ channel: process.env.BROWSER_CHANNEL });
  const page = await (await browser.newContext({ viewport: { width: 1000, height: 800 } })).newPage();
  page.setDefaultTimeout(8000);
  page.on('pageerror', (e) => errors.push(e.message));
  page.on('console', (m) => m.type() === 'error' && !m.text().includes('401') && errors.push(m.text()));
  // Chuyển trang là mất số liệu của trang cũ, nên giữ form lại, lấy số liệu rồi mới cho gửi đi.
  const coverage = [];
  const measure = async () => {
    coverage.push(...await page.coverage.stopJSCoverage());
    await page.coverage.startJSCoverage();
  };
  await page.coverage.startJSCoverage();
  await page.addInitScript(() => {
    const send = HTMLFormElement.prototype.submit;
    HTMLFormElement.prototype.submit = function () { window.held = () => send.call(this); };
  });
  const release = async () => {
    await page.waitForFunction(() => window.held);
    await measure();
    await page.evaluate(() => window.held());
  };
  const cdp = await page.context().newCDPSession(page);
  await cdp.send('WebAuthn.enable');
  const device = () => cdp.send('WebAuthn.addVirtualAuthenticator', { options: { protocol: 'ctap2', transport: 'internal', hasResidentKey: true, hasUserVerification: true, isUserVerified: true, automaticPresenceSimulation: true } });
  const { authenticatorId } = await device();
  const alert = page.locator('form[data-passkey] [role=alert]');

  const password1 = async () => {
    await page.goto(`${base}/admin/login`);
    await page.fill('[name=email]', email);
    await page.fill('[name=password]', password);
    await page.click('main button');
  };
  await password1();
  await page.fill('[name=code]', recovery1);
  await page.click('main button');
  await page.goto(`${base}/admin/password`);

  const add = async (name) => {
    await page.fill('[name=name]', name);
    await page.getByRole('button', { name: 'Thêm passkey' }).click();
  };
  await add('Máy tính <b>của tôi</b>');
  await release();
  await page.getByText('Đã thêm passkey').waitFor();
  assert.equal(await page.locator('tbody tr').count(), 1);
  if (shots) await page.screenshot({ path: `${shots}/passkey.png`, fullPage: true });
  await add('Lần nữa');
  await page.getByText('Thiết bị này đã có passkey').waitFor();

  // Trình duyệt không có passkey, hoặc quá cũ: nói rõ chứ không đứng im.
  await page.evaluate(() => { navigator.credentials.create = undefined; });
  await add('Lần nữa');
  await page.getByText('Trình duyệt này không dùng passkey được').waitFor();
  await measure();

  await page.context().clearCookies();
  await password1();
  if (shots) await page.screenshot({ path: `${shots}/passkey-login.png` });
  await cdp.send('WebAuthn.setUserVerified', { authenticatorId, isUserVerified: false });
  await page.getByRole('button', { name: 'Dùng passkey' }).click();
  await alert.getByText('Bạn đã huỷ').waitFor();
  await cdp.send('WebAuthn.setUserVerified', { authenticatorId, isUserVerified: true });
  await page.getByRole('button', { name: 'Dùng passkey' }).click();
  await release();
  await page.getByText('Shop a').first().waitFor();

  // Mất thiết bị thì vào bằng mã dự phòng.
  await page.context().clearCookies();
  await password1();
  await page.getByText('Không có passkey ở đây').click();
  await page.fill('[name=code]', recovery2);
  await page.getByRole('button', { name: 'Xác nhận' }).click();
  await page.getByText('Shop a').first().waitFor();

  assert.equal(missed(coverage, '/admin/passkey.js', 'internal/admin/templates/passkey.js'), '', 'passkey.js chưa được thử hết');
  assert.deepEqual(errors, []);
  await browser.close();
  console.log('đạt: passkey trong trình duyệt, phủ 100% passkey.js');
})().catch((e) => {
  console.error(errors);
  console.error(e);
  process.exit(1);
});
