# Cài PaymentGateway bản private

Dịch vụ chạy trên máy chủ của bạn, dùng tài khoản cổng thanh toán đứng tên bạn. Tiền vào thẳng tài khoản của bạn; không có dữ liệu nào gửi về nhà phát triển.

## Cần có

- Máy chủ Linux, 1 CPU, 1 GB RAM trở lên, có [Docker](https://docs.docker.com/engine/install/) và Docker Compose 2.24 trở lên.
- Một tên miền riêng, ví dụ `pay.example.com`, đã trỏ về máy chủ.
- Cổng 80 và 443 mở từ internet, để lấy chứng chỉ HTTPS và để cổng thanh toán gửi kết quả về.

Chỉ muốn xem thử trên máy mình thì chạy `./pgw install --trial`. Bản thử dùng cổng giả lập và không cần tên miền.

## Cài đặt

1. Kiểm tra gói tải về theo mục [Kiểm tra nguồn gốc](#kiểm-tra-nguồn-gốc), rồi giải nén:

   ```sh
   tar xzf paymentgateway-private-v1.0.0.tar.gz
   cd paymentgateway
   ```

2. Cài:

   ```sh
   ./pgw install --url https://pay.example.com
   ```

   Máy đã có nginx hay reverse proxy khác thì thêm `--own-proxy` và trỏ nó vào `127.0.0.1:8080`. Proxy phải gửi `X-Forwarded-For` có IP thật của khách.

3. Cất một bản của `secrets/master_keys` ở nơi khác máy chủ, ví dụ trình quản lý mật khẩu. Mất file này là mất mọi key cổng và không mở được bản sao lưu nào.

4. Mở link vừa in ra, tạo tài khoản của bạn và bật xác thực hai bước. Link dùng được một lần trong 60 phút; hết hạn thì chạy `./pgw setup-link`.

5. Trong trang quản trị: thêm kênh thanh toán với key của bạn, tạo API key cho ứng dụng, đặt địa chỉ nhận webhook. Cách nối ứng dụng nằm ở `docs/INTEGRATION.md` trong gói.

6. Chạy `./pgw check` và sửa những mục "Hỏng", "Chú ý".

## Sao lưu

Chạy hằng ngày bằng `crontab -e`, thay `/opt/paymentgateway` bằng thư mục của bạn:

```cron
17 2 * * *  /opt/paymentgateway/pgw backup >/dev/null
40 3 1 * *  /opt/paymentgateway/pgw verify >/dev/null
```

Dòng thứ hai mỗi tháng khôi phục thử bản mới nhất vào một database tạm rồi xoá đi. Ngừng sao lưu quá hai ngày thì trang quản trị sẽ báo.

Bản sao lưu nằm trong `backups/`, giữ 14 bản gần nhất, đã mã hoá bằng khoá chính. **Hãy chép chúng sang máy khác**, vì hỏng ổ đĩa là mất cả dữ liệu lẫn bản sao lưu:

```cron
30 2 * * *  rsync -a /opt/paymentgateway/backups/ user@may-khac:pgw-backups/
```

Đừng để `secrets/master_keys` cùng chỗ với bản sao lưu.

## Khôi phục

Trên máy đang chạy:

```sh
./pgw restore backups/pgw-20260102T021700Z.pgwb
```

Trên máy mới, sau khi mất máy cũ:

```sh
tar xzf paymentgateway-private-v1.0.0.tar.gz && cd paymentgateway
mkdir -m 700 secrets
nano secrets/master_keys            # dán lại khoá đã cất
chmod 644 secrets/master_keys
./pgw install --url https://pay.example.com
./pgw restore /đường/dẫn/pgw-….pgwb   # bỏ qua link thiết lập, tài khoản cũ có trong bản sao lưu
```

Dùng gói cùng phiên bản hoặc mới hơn bản đã tạo bản sao lưu.

Hệ thống không biết những gì xảy ra sau lúc sao lưu. Vì vậy khi khôi phục, nó **tạm dừng mọi lịch trừ thẻ** để không trừ khách hai lần, và huỷ mọi phiên đăng nhập. Làm theo danh sách ở trang **Hệ thống** trước khi thu tiền tiếp.

## Nâng cấp

Giải nén gói mới đè lên thư mục cũ. `.env`, `secrets/` và `backups/` không bị đụng tới:

```sh
tar xzf paymentgateway-private-v1.1.0.tar.gz --strip-components=1 -C /opt/paymentgateway
cd /opt/paymentgateway && ./pgw upgrade
```

Lệnh này tự sao lưu trước. Bản mới không chạy được thì nó quay về bản cũ, hoặc in ra lệnh khôi phục nếu cấu trúc database đã đổi. Dịch vụ ngừng vài giây trong lúc đổi.

## Cấu hình

Sửa `.env` hoặc `secrets/` rồi chạy `./pgw restart`. Trong đó có chú thích cho từng mục. Ba việc nên làm:

- **Giới hạn trang quản trị theo IP** bằng `ADMIN_IPS`, nếu dùng Caddy có sẵn. Dùng proxy riêng thì tự chặn `/admin`.
- **Nhận email khi có sự cố hoặc thay đổi nhạy cảm**, như cổng không trả lời, website không nhận được tin, đổi key cổng: đặt `MAIL_FROM` trong `.env`, và ghi vào `secrets/smtp_url` một dòng dạng `smtps://user:mat-khau@smtp.example.com:465`.

- **Theo dõi từ bên ngoài**: cho một dịch vụ theo dõi gọi `https://pay.example.com/status.json` mỗi phút và báo khi không thấy `"ok":true`. Máy chủ chết thì không tự gửi được email. Trang `/status` cho người xem.

Ứng dụng của bạn chạy cùng máy, webhook cần gửi tới địa chỉ nội bộ, thì đặt `WEBHOOK_ALLOW_PRIVATE=true`.

### Đổi khoá chính

1. Tạo khoá mới: `head -c 32 /dev/urandom | base64`.
2. Sửa `secrets/master_keys` thành `k2:<khoá mới>,k1:<khoá cũ>`, rồi `./pgw restart`.
3. Chạy `./pgw server rotate-keys`.
4. Cất cả dòng mới. **Giữ khoá cũ** chừng nào còn cần những bản sao lưu tạo bằng nó.

## Kiểm tra nguồn gốc

Mỗi bản phát hành được GitHub Actions build từ mã nguồn công khai và ký bằng [cosign](https://docs.sigstore.dev/cosign/system_config/installation/), không có khoá ký nào nằm trong tay một người. Thay `v1.0.0` bằng bản bạn tải:

```sh
cosign verify-blob paymentgateway-private-v1.0.0.tar.gz \
  --bundle paymentgateway-private-v1.0.0.tar.gz.sigstore.json \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity https://github.com/dh06dt2006-wq/PaymentGateway/.github/workflows/release.yml@refs/tags/v1.0.0
```

Gói ghi sẵn digest của image trong `image.env`, nên gói đúng thì image tải về cũng đúng.

## Khi có trục trặc

| Hiện tượng | Cách xử lý |
|---|---|
| Không lấy được chứng chỉ HTTPS | `./pgw compose logs caddy`; thường do tên miền chưa trỏ về máy hoặc cổng 80 bị chặn |
| Khách trả tiền xong mà đơn vẫn chờ | `./pgw check` để xem cổng có gọi vào được địa chỉ công khai không |
| Mất điện thoại xác thực hoặc thiết bị có passkey | `./pgw server reset-2fa -email ban@example.com` |
| Trùng dải mạng khi cài | Đặt `PGW_SUBNET` trong `.env` sang dải khác, ví dụ `10.99.5.0/24` |
| Dịch vụ không lên | `./pgw logs` |

Gỡ hẳn, **xoá cả dữ liệu**: `./pgw compose down --volumes`.
