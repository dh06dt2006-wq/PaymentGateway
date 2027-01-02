'use strict';
const fs = require('node:fs');
const path = require('node:path');

// missed trả phần mã trong file (tính từ gốc dự án) chưa chạy lần nào, từ số liệu độ phủ của Chromium.
module.exports = function missed(coverage, url, file) {
  const source = fs.readFileSync(path.join(__dirname, '../..', file), 'utf8');
  const run = new Uint8Array(source.length);
  for (const e of coverage.filter((c) => c.url.endsWith(url))) {
    const once = new Uint8Array(source.length); // khoảng trong cùng ghi đè khoảng ngoài
    for (const r of e.functions.flatMap((f) => f.ranges)) once.fill(r.count ? 1 : 0, r.startOffset, r.endOffset);
    once.forEach((x, i) => (run[i] |= x));
  }
  return [...source].filter((c, i) => !run[i] && c.trim()).join('');
};
