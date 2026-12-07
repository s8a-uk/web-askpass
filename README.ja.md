# askpw (web-askpass)

[English](README.md) | 日本語

![定期実行するコマンドがパスワードなどを求めると、askpw が自分で用意した通知の手段（プッシュ通知やメールなど）で知らせ、スマホや PC のブラウザの画面で入力すると、コマンドがその値で続きを実行する流れの図](docs/overview.ja.png)

`askpw` は、コマンドが求めるパスワード・パスフレーズ・PIN・OTP を、そのコマンドを動かしている端末ではなく、スマホなどのブラウザから入力できるようにするツールです。どんなコマンドでも包めます。cron や systemd のジョブ、CI、長く動かしておくスクリプトなど、端末の前にいないときに入力を求められる場面で役に立ちます。

コマンドを疑似端末（PTY）の中で動かし、入力を求められたら使い捨ての URL を用意して、好きな通知用コマンドで知らせ、入力された値をコマンドに書き込みます。入力画面は Cloudflare Access で守った Cloudflare Tunnel で公開できるので、サーバに外からの入口を開ける必要はありません。

`askpw` は 1 つの静的なバイナリで、使う部品を最小限にしています。パスワードを扱うものなので、中身を読んで確かめられる大きさに保つためです。

- 依存するライブラリは [`golang.org/x/sys`](https://pkg.go.dev/golang.org/x/sys)（Go 公式のシステムコールのパッケージ）だけで、ほかは Go の標準ライブラリです。cgo も、PTY や Web のフレームワークも、Cloudflare の SDK も使いません（API は直接呼びます）。
- 入力画面は、バイナリに埋め込んだ HTML 1 つで、外部のスクリプト・スタイル・フォント・画像を読みません。
- 動かすときに要るのは、Cloudflare で公開する場合の `cloudflared` と、通知用コマンドが使うものだけです。

例：cron で毎晩動かすバックアップ

```cron
30 3 * * *  /usr/local/bin/askpw run --label backup -- /usr/local/bin/backup.sh
```

1. `backup.sh` が `Enter passphrase:` と出して止まる。
2. スマホに `https://ask.example.com/<トークン>` のような URL の通知が届く。
3. メールに届くワンタイム PIN で Cloudflare Access にログインし、パスフレーズを入れる。
4. `askpw` がそれをコマンドに書き込む。コマンドが終わると画面に終了コードが出て、URL は使えなくなる。

## 目次

- [必要なもの](#必要なもの)
- [インストール](#インストール)
- [クイックスタート](#クイックスタート)
- [コマンド](#コマンド)
- [オプションと環境変数](#オプションと環境変数)
- [設定ファイル](#設定ファイル)
- [通知](#通知)
- [終了コード](#終了コード)
- [セキュリティ](#セキュリティ)
- [制限](#制限)
- [開発](#開発)
- [ライセンス](#ライセンス)

## 必要なもの

- Linux（amd64 か arm64）。
- Cloudflare で公開する場合（`--publish cloudflared`）：
  - [cloudflared](https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/downloads/) 2025.4.0 以降（`--token-file` を使うため）。Cloudflare の公式パッケージで入れてください。同梱はしていません。
  - Cloudflare に置いたドメイン、アカウントで Zero Trust を有効にしておくこと（`askpw cloudflare up` の前にダッシュボードで）、API トークン（[Cloudflare の準備](#2-cloudflare-の準備)）。
- サンプルの通知用スクリプトを使う場合：`curl`、`jq` と、[ntfy](https://ntfy.sh/) のサーバかトピック、または Cloudflare Email Service。

## インストール

[GitHub Releases](https://github.com/s8a-uk/web-askpass/releases) から機械に合うアーカイブと `SHA256SUMS` を取り、確かめます。

```sh
v=0.1.0 arch=arm64   # または amd64
curl -fLO https://github.com/s8a-uk/web-askpass/releases/download/v$v/askpw_${v}_linux_$arch.tar.gz
curl -fLO https://github.com/s8a-uk/web-askpass/releases/download/v$v/SHA256SUMS
sha256sum --ignore-missing -c SHA256SUMS
gh attestation verify askpw_${v}_linux_$arch.tar.gz -R s8a-uk/web-askpass   # 任意：ビルドの来歴
tar -xzf askpw_${v}_linux_$arch.tar.gz
sudo install -m 755 askpw_${v}_linux_$arch/askpw /usr/local/bin/
```

各アーカイブには `askpw`、`LICENSE`、`README.md`、`README.ja.md` が入っています。`gh attestation verify` は、アーカイブがこのリポジトリのリリース用ワークフローで作られたことを確かめます。

Go 1.27.2 以降があれば `go install github.com/s8a-uk/web-askpass/cmd/askpw@latest` でも入ります。

## クイックスタート

### 1. 手元で試す

```sh
askpw run -- sudo -k true
```

通知用コマンドがないときは、プロンプトが出たところで URL を標準エラーに出します。

```
askpw: waiting for input (sudo: [sudo] password for you:)
askpw: open http://localhost:2525/<token>
```

同じ機械のブラウザで開き、パスワードを入れます。この方式（`--publish none`、既定）は `127.0.0.1:2525` で平文の HTTP を配ります。

### 2. Cloudflare の準備

サーバごとに 1 回行います。**サーバごとにトンネルとホスト名を分けてください**（例：`ask-nas.example.com` と `ask-pi.example.com`）。1 つのトンネルのトークンを複数のサーバで使ってはいけません（[制限](#制限)）。

1. Cloudflare のダッシュボードで、アカウントの Zero Trust を有効にする（チームのドメイン `<team>.cloudflareaccess.com` ができる）。
2. 次の権限の API トークンを作る。

   | 範囲 | 権限 |
   |---|---|
   | Account | Cloudflare Tunnel: Edit |
   | Account | Access: Apps and Policies: Edit |
   | Account | Access: Organizations, Identity Providers, and Groups: Edit |
   | Zone | DNS: Edit |
   | Zone | Zone: Read |

   名前は API の資料のものです。ダッシュボードでの表記は少し違うことがあります。
3. `askpw run` を動かすユーザ（root の crontab なら root）で `askpw cloudflare up` を実行する。

   ```sh
   read -rs CLOUDFLARE_API_TOKEN && export CLOUDFLARE_API_TOKEN   # トークンをシェルの履歴に残さない
   sudo --preserve-env=CLOUDFLARE_API_TOKEN askpw cloudflare up \
     --hostname ask.example.com --access-email you@example.com
   ```

   トンネルと ingress（`ask.example.com` → `http://127.0.0.1:2525`、それ以外は 404）、Access のポリシーとアプリケーション（メールのワンタイム PIN だけ、セッションは 24 時間）、最後にプロキシする DNS レコードの順で作ります（Access が付く前にホスト名が引けないようにするため）。トンネルのトークンを `tunnel-token`（権限 600）に書き、同じディレクトリに設定ファイル（権限 600）を作ります。この例では `/etc/askpw/config.toml` です。

   ```toml
   # Created by "askpw cloudflare up".
   publish = "cloudflared"
   public_url = "https://ask.example.com"
   port = 2525

   [cloudflare]
   tunnel_name = "askpw-myserver"

   [access]
   team_domain = "myteam.cloudflareaccess.com"
   aud = "…"
   emails = ["you@example.com"]
   ```

   設定ファイルがすでにあるときは書き換えず、足す・直すべき行を表示します。

`askpw cloudflare status` は、Cloudflare 側にあるものと、設定ファイルがそれに合っているかを表示します。`up` は何度実行しても大丈夫で、`--access-email` の一覧の変更なども反映します。`askpw cloudflare down` は `up` が作ったもの（DNS レコード、Access のアプリケーションとポリシー、トンネル、`tunnel-token`）を消し、設定ファイルから消すべき行を案内します。設定ファイルと、アカウントのワンタイム PIN のログイン方法は消しません。

### 3. 通知を設定し、ジョブに組み込む

ntfy 用のサンプルの通知用コマンドを入れ（[通知](#通知)）、設定ファイルに足します。

```toml
notify_cmd = "/usr/local/lib/askpw/ntfy.sh"
```

`ntfy.sh` は設定を環境変数から読むので、crontab に書きます。

```cron
NTFY_URL=https://ntfy.example.com
NTFY_TOPIC=askpw
30 3 * * *  /usr/local/bin/askpw run --label backup -- restic backup /srv
```

systemd のサービスなら、通知用の設定は root だけが読めるファイルに置きます（unit ファイルは誰でも読めます）。

```ini
[Service]
Type=oneshot
# /etc/askpw/notify.env（権限 600）：NTFY_URL=https://ntfy.example.com、NTFY_TOPIC=… を 1 行ずつ
EnvironmentFile=/etc/askpw/notify.env
ExecStart=/usr/local/bin/askpw run --label backup -- /usr/local/bin/backup.sh
```

ほかの例：

```sh
askpw run -- sudo -k /usr/local/sbin/maintenance              # sudo のパスワード
askpw run -- ssh-add /root/.ssh/id_ed25519                   # 鍵のパスフレーズ
askpw run --allow-echo --prompt '(?i)otp code:\s*$' -- vpn-login   # エコーオンで入力する OTP
```

## コマンド

```
askpw run [options] -- command [args...]
askpw cloudflare up|status|down [options]
askpw version
```

`run` は省略できません。オプションは `--label x`、`--label=x`、`-label x` のどれでも書けます。`askpw run -h` と `askpw cloudflare -h` でオプションの一覧が出ます。

## オプションと環境変数

どの設定にも、オプション・環境変数・設定ファイルのキーがあります：`--publish-timeout` ↔ `ASKPW_PUBLISH_TIMEOUT` ↔ `publish_timeout`。表の中のキーは表の名前を前に付けます（`[access]` の `team_domain` ↔ `ASKPW_ACCESS_TEAM_DOMAIN`）。優先順位は **オプション ＞ 環境変数 ＞ 設定ファイル ＞ 既定値** です。

時間は Go の書き方です：`300ms`、`30s`、`5m`（設定ファイルでは文字列：`input_timeout = "5m"`）。秒の数値だけはエラーになります。環境変数では、真偽は `true` か `false`、一覧はカンマ区切りです。

`askpw run`：

| オプション | 設定ファイル | 既定値 | 内容 |
|---|---|---|---|
| `--config` | —（`ASKPW_CONFIG`） | [設定ファイル](#設定ファイル)を参照 | 読む設定ファイル |
| `--lang` | `lang` | `en` | メッセージと画面の言語：`en` か `ja` |
| `--label` | `label` | コマンド名 | 画面と通知に出す名前 |
| `--prompt` | `prompt` | 下記 | 出力の最後の行に当てる正規表現（[RE2](https://github.com/google/re2/wiki/Syntax)） |
| `--allow-echo` | `allow_echo` | `false` | エコーオンのプロンプト（OTP など）にも答える |
| `--no-output` | `no_output` | `false` | コマンドの出力を標準出力に流さない。標準出力が閉じたら（読み手が終わったパイプなど）、流すのをやめてコマンドは続ける |
| `--input-timeout` | `input_timeout` | `5m` | 1 回の入力を待つ時間 |
| `--max-repeats` | `max_repeats` | `3` | 同じプロンプトを続けて聞く回数（パスワードを間違えると同じプロンプトがまた出る） |
| `--max-inputs` | `max_inputs` | `0` | 答えるプロンプトの種類の数。次の違うプロンプトが出たら、コマンドを止める（`0`：上限なし） |
| `--output-idle` | `output_idle` | `300ms` | プロンプトかどうかを見る前に、出力が止まっているべき時間 |
| `--unpublish-after` | `unpublish_after` | `1m` | 答えてからこの時間プロンプトが出なければ、入力画面と**トンネルを閉じ**、ポートを空ける。後でプロンプトが出たら、新しい URL で開き直して通知する（`0`：コマンドが終わるまで開いたまま） |
| `--close-grace` | `close_grace` | `5s` | 画面を閉じる前に、終わり（コマンドの終了や、受付の終了）が画面に届くのを待つ時間 |
| `--bind` | `bind` | `127.0.0.1` | 待ち受ける IP アドレス（または `localhost`） |
| `--port` | `port` | `2525` | 待ち受けるポート（`0` は空きポート。`none` だけ） |
| `--public-url` | `public_url` | `http://localhost:<port>` | URL の先頭。`cloudflared` では `https://<ホスト名>` だけ |
| `--publish` | `publish` | `none` | `none` か `cloudflared` |
| `--cloudflared` | `cloudflared` | `cloudflared` | cloudflared のパス。`notify_cmd` と同じく、持ち主が自分か root で、グループとその他が書き込めないこと |
| `--publish-timeout` | `publish_timeout` | `30s` | トンネルの接続を待つ時間 |
| `--notify-cmd` | `notify_cmd` | なし | 出来事ごとに標準入力で JSON を受け取る実行ファイルのパス |
| `--notify-timeout` | `notify_timeout` | `10s` | 通知 1 回の上限 |
| `--verbose` | `verbose` | `false` | HTTP のリクエストなど細かいログも出す |
| — | `[access]` の `team_domain`・`aud`・`emails` | — | Access の設定。`cloudflared` では必須（`cloudflare up` が書く） |

既定のプロンプトは `(?i)(password|passphrase|passcode|verification code|pin)[^\n]*[:：]\s*$` です。答えるのは、出力が `--output-idle` の間止まり、最後の行が一致し、端末のエコーがオフ（`--allow-echo` がなければ）のときだけです。

`askpw cloudflare up|status|down`：

| オプション | 設定ファイル | 既定値 | 内容 |
|---|---|---|---|
| `--hostname` | —（`public_url` のホスト名） | — | 公開するホスト名。例：`ask.example.com` |
| `--access-email` | `[access]` の `emails` | — | Access で許可するメールアドレス（繰り返し可。`up` では 1 つ以上）。`up` だけ |
| `--tunnel-name` | `[cloudflare]` の `tunnel_name` | `askpw-<この機械のホスト名>` | トンネルの名前 |
| `--port` | `port` | `2525` | トンネルの転送先のローカルのポート。`up` だけ |
| `--config`、`--lang` | | | `run` と同じ |

設定ファイルがまだない最初の `up` では、`--hostname` と `--access-email` が必須です。まだないファイルを `--config` で指定できるのは、それを作る `up` だけです。`status` は、オプションや環境変数ではなく、設定ファイルそのものを Cloudflare と比べます。`up` は毎回 Access のアプリケーションとポリシーを設定し直すので、ダッシュボードで足した規則やポリシーは消えます。`status` はそれらを知らせます。

そのほかの環境変数：

| 名前 | 使う場面 | 内容 |
|---|---|---|
| `CLOUDFLARE_API_TOKEN` | `cloudflare` | API トークン（必須）。保存しない |
| `CLOUDFLARE_ACCOUNT_ID` | `cloudflare` | アカウント ID（省略可。既定はゾーンの持ち主のアカウント） |
| `TUNNEL_TOKEN` | `run` | `tunnel-token` がないときだけ使い、cloudflared に引き継ぐ（コンテナ向け） |

`askpw` は、コマンドと通知用コマンドの環境から `TUNNEL_TOKEN`・`TUNNEL_TOKEN_FILE`・`CLOUDFLARE_API_TOKEN` を除きます。ほかの変数（crontab に書いた通知用の `NTFY_TOKEN` など）は、コマンドにも渡ります。また、コマンドは `LC_ALL=C.UTF-8` で動かします（多くのプロンプトが英語になります）。

## 設定ファイル

次のうち、最初に見つかったものを読みます。

1. `--config` か `ASKPW_CONFIG`
2. `$XDG_CONFIG_HOME/askpw/config.toml`（既定は `~/.config/askpw/config.toml`）
3. `/etc/askpw/config.toml`

読むのは 1 つだけで、合成はしません。ファイルの持ち主が自分か root で、グループとその他が書き込めないことが必要です。満たさなければ起動しません。`tunnel-token` は同じディレクトリに置き、持ち主が `askpw` を動かすユーザで、グループとその他に権限がないことが必要です。`cloudflare up` を実行したユーザと別のユーザで `askpw run` を動かすときは、両方のファイルの持ち主を変えてください。

ファイルは [TOML](https://toml.io/) の一部で、内蔵の小さな読み取り器で読みます。受け付けるものは本物の TOML でも同じ意味になります。それ以外の書き方は、知らない表・知らないキー・型の違いと同じく、行番号付きのエラーになります（黙って読み飛ばしません）。

| 書ける | 例 |
|---|---|
| コメント（値の後ろも可） | `# comment` |
| `key = value`（キーは英数字・`_`・`-` だけ） | `port = 2525` |
| 基本文字列。エスケープは `\" \\ \b \t \n \f \r \uXXXX \UXXXXXXXX` | `public_url = "https://ask.example.com"` |
| リテラル文字列（エスケープなし。正規表現に便利） | `prompt = '(?i)otp code:\s*$'` |
| 10 進の整数（符号可） | `max_repeats = 3` |
| 真偽値 | `allow_echo = true` |
| 1 行の文字列の配列（最後のカンマ可） | `emails = ["you@example.com", "other@example.com"]` |
| 1 段の表：`[cloudflare]`、`[access]` | `[access]` |

書けないもの：引用符付きのキーと `a.b` の形のキー、入れ子の表（`[a.b]`）、表の配列（`[[a]]`）、インライン表（`{ ... }`）、複数行の文字列、複数行にまたがる配列や文字列以外の配列、浮動小数点、日付と時刻、数の `_` 区切り、16 進・8 進・2 進。時間は文字列で書きます（`"5m"`）。

## 通知

`--notify-cmd` は実行ファイルのパス 1 つです。出来事ごとに 1 回、引数なし・シェルなしで起動し（パスに空白があっても動きます）、標準入力に JSON を 1 つ渡します。通知は起きた順に 1 件ずつ送ります。標準出力は捨て、標準エラーは `askpw` の標準エラーに流れます。失敗や時間切れ（`--notify-timeout`）はログに書くだけで、コマンドは止めません。パスが存在しない、実行できない、または自分か root 以外が書き換えられる（持ち主が自分か root でない、グループかその他が書き込める）ときは、`askpw run` はコマンドを起動する前に 125 で終わります。時間切れのときは、通知用コマンドと、それが起動したものをまとめて止めます。通知用コマンドは `askpw` の環境変数を引き継ぐ（上のトークンは除く）ので、ジョブごとの値は環境変数で渡します。

```sh
NTFY_TOPIC=backup askpw run --notify-cmd /usr/local/lib/askpw/ntfy.sh -- restic backup /srv
```

URL は JSON の中にだけあります。通知用コマンドがあるとき、`askpw` は URL をログに出しません。

```json
{"version":1,"event":"prompt","time":"2026-12-06T03:30:12+09:00","session":"a1b2c3d4","label":"backup","host":"myserver",
 "prompt":"Enter passphrase:","count":1,"secret":true,"url":"https://ask.example.com/…","expires_at":"2026-12-06T03:35:12+09:00"}
{"version":1,"event":"done","time":"2026-12-06T03:41:03+09:00","session":"a1b2c3d4","label":"backup","host":"myserver","code":0,"reason":"exit"}
```

| 項目 | 出来事 | 内容 |
|---|---|---|
| `version` | 全部 | `1` |
| `event` | 全部 | `prompt`（画面が開ける状態で入力を待っている）か `done`（画面とトンネルを閉じた） |
| `time` | 全部 | RFC 3339 |
| `session` | 全部 | この実行の ID（16 進 8 桁）。`prompt` と `done` を結び付ける |
| `label`、`host` | 全部 | `--label` とホスト名 |
| `prompt` | `prompt` | プロンプトの最後の行 |
| `count` | `prompt` | 同じプロンプトの何回目か（1 から） |
| `secret` | `prompt` | エコーオフなら `true` |
| `url` | `prompt` | 入力画面の URL。秘密として扱う。`--unpublish-after` で閉じた後に開き直すと変わる |
| `expires_at` | `prompt` | この入力の期限（RFC 3339） |
| `code` | `done` | `askpw` の終了コード |
| `reason` | `done` | `exit`・`timeout`・`max_repeats`・`max_inputs`・`publish_failed`・`signal` |

`done` はプロンプトが一度も出なくても送るので、ジョブの終了を知るのにも使えます（要らなければスクリプトで捨ててください）。JSON の中身は `--lang` で変わりません。知らない項目は無視してください。項目の追加では `version` を上げません。

`askpw` は自分では通知を送りません。通知用コマンドは自分で用意します。このリポジトリの [`examples/notifiers/`](examples/notifiers/) にサンプルが 2 つあります（配布アーカイブには入っていません）。どちらも `curl` と `jq` を使い、URL・トークン・トピック・アドレスをコマンドの引数に載せません。アクセス制御のない公開の ntfy サーバでは、トピック名だけが秘密です。長いランダムな名前にするか、`NTFY_TOKEN` か自前のサーバを使ってください。

| サンプル | 送るもの | 環境変数 |
|---|---|---|
| [`ntfy.sh`](examples/notifiers/ntfy.sh) | [ntfy](https://ntfy.sh/) のプッシュ通知 | `NTFY_URL`（サーバの URL）、`NTFY_TOPIC`、任意で `NTFY_TOKEN`（アクセストークン） |
| [`cloudflare-email.sh`](examples/notifiers/cloudflare-email.sh) | [Cloudflare Email Service](https://developers.cloudflare.com/email-service/) の REST API でメール | `CF_MAIL_ACCOUNT_ID`、`CF_MAIL_TOKEN`（権限が「Email Sending: Edit」だけの API トークン。`askpw` は `CLOUDFLARE_API_TOKEN` を通知用コマンドに渡しません）、`CF_MAIL_FROM`、`CF_MAIL_TO` |

`cloudflare-email.sh` を使うには、送信元のドメインをダッシュボードで Email Sending に登録します。アカウントで確認済みの宛先（Email Routing → Destination Addresses）へは、どのプランでも無料で送れます。ほかの宛先には Workers の有料プランが要ります。メールのリンクを確かめるために先に開くメールサービスがあります。`cloudflared` 方式なら Access のログインで止まりますが、`none` 方式では、そうした仕組みに入力画面を先に取られることがありえます。

使うときは、中身を読んでから、使う版のタグのものを入れてください。

```sh
curl -fLO https://raw.githubusercontent.com/s8a-uk/web-askpass/v$v/examples/notifiers/ntfy.sh
sudo install -D -m 755 ntfy.sh /usr/local/lib/askpw/ntfy.sh
```

## 終了コード

`askpw run`：

| コード | 意味 |
|---|---|
| コマンドの終了コード | コマンドが自分で終わった（`reason: exit`） |
| 128 + N | コマンドがシグナル N で終わった。または `askpw` がシグナル N（SIGTERM・SIGHUP・SIGINT）を受けて止めた（`reason: signal`） |
| 124 | `askpw` がコマンドを止めた：`--input-timeout` までに入力がない、同じプロンプトが `--max-repeats` 回を超えた、`--max-inputs` 種類の後にさらにプロンプトが出た、画面を公開できない（`timeout`・`max_repeats`・`max_inputs`・`publish_failed`） |
| 125 | `askpw` 自身のエラー（オプション、設定ファイル、PTY、cloudflared やトンネルのトークンがない、など）。コマンドは起動していない |
| 126 | コマンドを実行できない |
| 127 | コマンドが見つからない |

止めるときは SIGTERM を送り、10 秒で終わらなければ SIGKILL を送ります。`timeout(1)` と同じく、コマンドが自分で 124〜127 を返すこともありえます。

`askpw cloudflare`：成功 0、失敗 1、使い方の間違い 2。

## セキュリティ

- **画面を守るもの。** URL には 256 ビットの乱数のトークンが入ります。`cloudflared` では Cloudflare Access が許可したメールアドレスの人だけを通し、`askpw` 自身もすべてのリクエストの Access の JWT（署名・宛先・発行元・期限・メールアドレス）を確かめます。最初に画面を開いたブラウザに紐付き、ほかは 403 になります。URL はコマンドの終了で失効します。
- **リンクのプレビューやスキャナ**が JavaScript を動かさずに先に URL を開いても、画面は取られません。紐付けは GET ではなく、画面の JavaScript が出す POST で行います。JavaScript を動かすスキャナは、`cloudflared` なら Access のログインで止まりますが、`none` 方式では画面を取ることがありえます。
- **フィッシング。** URL は常に自分の決まったホスト名です。パスワードを入れる前に、URL と、画面に出るホスト名・ラベルを確かめてください。
- **見えるもの。** 画面と通知に出るのは、ラベル・ホスト名・プロンプトの最後の 1 行だけで、コマンドの出力や引数は出しません。ログには各プロンプトの最後の 1 行と、通知用コマンドがないときは（開けるように）入力画面の URL を書きます。PTY の出力とそれ以外の URL のパスは書かず、リクエストは `--verbose` のときだけ（メソッド・リクエストの種類・結果）書きます。入力の制御文字は拒否します。
- **Cloudflare に見えるもの。** 入力は TLS の中を通りますが、Cloudflare では平文になります。E2E の暗号化はありません。
- **`none` 方式**は平文の HTTP で、URL だけが鍵です。URL を持つ人は先に画面を取れます。それでパスワードを盗まれることはありません（本人は 403 になり、入力しないため）が、でたらめな値を送られることはあります。インターネットから使うなら `cloudflared` を使うか、認証付きの自前のリバースプロキシを前に置いてください。
- **プロンプトの検知は推測です。** 誤検知すると、秘密を間違った場面でコマンドに送ることになります。エコーオンのプロンプトには `--allow-echo` がないと答えません。値はコマンドにしか渡しませんが、コマンドがそれを表示・記録することはありえます。エコーオンのときは、エコーされた値をできる範囲で出力から取り除きます（行を描き直すプログラムでは残ることがあります）。答えを書き込む前にコマンドがエコーを戻したとき（待つのをやめたときなど）は、答えを書き込みません。
- **メモリ上の秘密。** `askpw` は core とほかのプロセスからのメモリの読み取りを止め（`PR_SET_DUMPABLE`）、自分で作る入力の写しは使い終わったら消します。ただし、PTY を読むバッファは消さず、JSON を読むときにできる Go の文字列は GC まで消せず、メモリはスワップに書き出されることもあります。サーバの root はすべてを読めます。
- **トークン。** トンネルのトークンは `tunnel-token`（権限 600）に置き、cloudflared にはファイルのパスで渡します。ほかの人が読める権限なら起動しません。トークンを持つ人は、そのホスト名の行き先を横取りできます（Access のログインは必要）。漏れたら `cloudflare down` と `up` で作り直してください。API トークンは `askpw cloudflare` のときだけ環境変数から読み、保存しません。
- **設定ファイルはコマンドを動かせます**（`notify_cmd` は `askpw` の権限で動く）。そのため、ほかの人が書き込めないことを求めます。設定ファイル・`tunnel-token`・通知用コマンド・cloudflared を置くディレクトリも、自分か root だけが書き込めるようにしてください。`askpw` が確かめるのはファイルだけで、ディレクトリは見ません。

## 制限

### 使えないコマンド

`askpw` は「入力を求められたら答え、あとは終わるまで待つ」ためのものです。次のようなコマンドには使えません。

- **答えた後も対話が続くもの**：`askpw` は自分の標準入力をコマンドに渡さず、画面にもプロンプトの行しか出さないので、最初の入力の後は操作できず、止まったままになります。
- **端末の外で尋ねるもの**：GUI の入力画面で尋ねるものや、端末を使わずに入力を読むもの。

### そのほか

- **1 つのトンネルのトークンは 1 台のサーバだけで使う。** トンネルへのリクエストは、つながっている cloudflared のどれかに届くため、2 台で共有すると画面が別のサーバに届きます。サーバごとにトンネルとホスト名を分けてください。`cloudflare up` は、今つながっているトンネルを、手元に `tunnel-token` がない状態では使い回しません。
- **開いておける入力画面は 1 台に 1 つ。** 同じサーバで、1 つ目のジョブの入力画面が開いている間に 2 つ目のジョブも入力を求めると、2 つ目はポートを取れずに 124（`publish_failed`）で止まります。入力を求めないジョブはポートを使いません。入力画面は、最後に答えてから `--unpublish-after` で閉じます。
- `--max-repeats` と `--max-inputs` は、プロンプトの最後の行の文字列で見分けます。同じ文言の別の質問は「同じプロンプトの繰り返し」と数え、毎回文言が変わるプロンプト（残りの回数を出すものなど）は「別のプロンプト」と数えます。
- **検知できないプロンプト：** 出力が止まらないもの（スピナー、進み具合の表示。`--output-idle` の静止を待つため）、flush しない Python のプロンプト、全画面（curses）のプログラム（`TERM` も要りますが、cron は設定しません）。`/dev/tty` に直接書くプロンプトは、PTY の中で動かすので検知できます。
- `--input-timeout` はプロンプトを検知してから数えます。検知できないとき（`--allow-echo` なしのエコーオンのプロンプトも含む）は、コマンドが待つ限り `askpw` も待ちます。必要なら `timeout(1)` や systemd の `TimeoutStartSec=` でジョブ全体を区切ってください。
- ほかの言語や形のプロンプトには `--prompt` が要ります。書き方は RE2 です（先読み・後読み・後方参照は使えません）。
- `askpw` 自身の標準入力はコマンドに渡しません。入力はブラウザからだけです。
- 既定のポート 2525 は、メールの中継ソフトが使うことがあります。ぶつかるときは `port` を変えてください（トンネルの転送先も変わるので、`cloudflare up` をもう一度実行します）。
- `askpw` が SIGKILL で強制終了されても cloudflared は止まりますが、Cloudflare 側は 1 分ほど 502 を返し続けることがあります。
- Linux の amd64 と arm64 だけです。

## 開発

すべて Docker Compose の開発用コンテナで動かします。ホストに Go は要りません。

| コマンド | 内容 |
|---|---|
| `make image` | 開発用イメージを作る |
| `make build` | `bin/askpw` を作る |
| `make test` | 単体テスト |
| `make e2e` | 黒箱テスト（数分かかる） |
| `make lint` | `gofmt -l` と `go vet` |
| `make fmt` | `gofmt -w` |
| `make dist` | `dist/askpw_<版>_linux_{amd64,arm64}.tar.gz` と `dist/SHA256SUMS` を作る |
| `make shell` | コンテナのシェル |
| `make clean` | `bin/` と `dist/` を消す |

版は `git describe` から取ります（`make dist VERSION=0.1.0` で指定もできます）。タグ `v*` を push すると、テストを通してから `make dist-local`（コンテナを使わない `make dist`）でリリースを作り、アーカイブに来歴の証明を付けて GitHub Releases に載せます。

言語を足すときは、`en.json` と同じキーの `internal/msg/locales/<言語コード>.json` を置いてください。キーと `%` の指定が英語とそろっているかは `make test` が確かめます。

## ライセンス

[MIT](LICENSE)
