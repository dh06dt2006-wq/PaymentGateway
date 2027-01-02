// Khối thanh toán của WooCommerce, với window giả.
const test = require('node:test');
const assert = require('node:assert');

test('đăng ký phương thức với đúng tên, mô tả và chữ trên nút', () => {
	let m;
	const createElement = (type, props, ...children) => ({ type, children });
	const load = (data) => {
		globalThis.window = {
			wp: { element: { createElement }, htmlEntities: { decodeEntities: (s) => s.replaceAll('&amp;', '&') } },
			wc: {
				wcSettings: { getSetting: (name, fallback) => (name === 'paymentgateway_data' && data) || fallback },
				wcBlocksRegistry: { registerPaymentMethod: (x) => { m = x; } },
			},
		};
		delete require.cache[require.resolve('../assets/blocks.js')];
		require('../assets/blocks.js');
		delete globalThis.window;
	};
	load({ title: 'Ví &amp; thẻ', description: 'Chọn cổng', button: 'Tiếp tục' });
	assert.equal(m.name, 'paymentgateway');
	assert.deepEqual(m.label, { type: 'span', children: ['Ví & thẻ'] });
	assert.equal(m.ariaLabel, 'Ví & thẻ');
	assert.equal(m.placeOrderButtonLabel, 'Tiếp tục');
	assert.deepEqual(m.content.type(), { type: 'p', children: ['Chọn cổng'] });
	assert.equal(m.canMakePayment(), true);
	assert.deepEqual(m.supports, { features: ['products'] });
	load(undefined); // máy chủ chưa gửi gì: không hỏng trang thanh toán
	assert.equal(m.ariaLabel, '');
});
