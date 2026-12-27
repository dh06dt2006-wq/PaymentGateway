#!/bin/sh
# Chạy một lần khi tạo database: dịch vụ dùng tài khoản thường, không phải superuser.
set -eu
psql -v ON_ERROR_STOP=1 -U postgres -v pw="$(cat /run/secrets/db_app_password)" <<'SQL'
CREATE ROLE pgw LOGIN PASSWORD :'pw';
CREATE DATABASE pgw OWNER pgw;
REVOKE CONNECT ON DATABASE pgw FROM PUBLIC;
SQL
