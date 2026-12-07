# 開発・テスト用のイメージ（配布はしない）
# Pinned by version and digest; Dependabot updates both. The release workflow reads the Go version here.
FROM golang:1.27.2@sha256:820153096fda4de6ac1b7194d12e416b7dd8f4e9a33d17e0345b111b945162d8
RUN apt-get update \
 && apt-get install -y --no-install-recommends sudo openssh-client gcc libc6-dev python3 curl jq ca-certificates make \
 && rm -rf /var/lib/apt/lists/*
# cloudflared は Cloudflare 公式の apt リポジトリから入れる
RUN mkdir -p --mode=0755 /usr/share/keyrings \
 && curl -fsSL https://pkg.cloudflare.com/cloudflare-main.gpg -o /usr/share/keyrings/cloudflare-main.gpg \
 && echo 'deb [signed-by=/usr/share/keyrings/cloudflare-main.gpg] https://pkg.cloudflare.com/cloudflared any main' \
    > /etc/apt/sources.list.d/cloudflared.list \
 && apt-get update && apt-get install -y --no-install-recommends cloudflared \
 && rm -rf /var/lib/apt/lists/*
# 検証用のユーザ。sudo のパスワード入力を試すため、パスワードを付けて sudo グループに入れる
RUN useradd -m -s /bin/bash dev && echo 'dev:devpass' | chpasswd && usermod -aG sudo dev \
 && mkdir -p /go/pkg/mod /home/dev/.cache/go-build && chown -R dev:dev /go /home/dev/.cache
ENV CGO_ENABLED=0
USER dev
WORKDIR /src
