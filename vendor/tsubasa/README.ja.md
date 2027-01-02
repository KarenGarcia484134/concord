<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/cover-dark.png">
    <img src="docs/cover.png" alt="tsubasa: つばさ、つなぐ！ (Tsubasa, tsunagu!)" width="100%">
  </picture>
</p>

[English](README.md) | **日本語**

# tsubasa

**回線の質が悪くても速い VPN です。** tsubasa は通信を UDP で自分のサーバーまで運び、失われたパケットを、送り直しを待たずに作り直します。

ダウンロード 1 本の速度（Mbit/s）。1 Gbit/s、往復 120 ms の試験回線での測定です。

| 片道ごとの損失 | WireGuard | WireGuard（TCP は BBR） | **tsubasa** |
|---|---|---|---|
| なし | 633 | 504 | **895** |
| 1 % | 1.3 | 407 | **721** |
| 5 % | 0.5 | 278 | **651** |
| 10 % | 0.3 | 111 | **587** |

[測定方法](docs/measurements.md)（英語）。自分のマシンで同じ測定ができるスクリプトもあります。

tsubasa はサーバー側です。パソコンやスマートフォンで使うアプリは **[yamabiko](https://github.com/AFK-in-RL/yamabiko/blob/main/README.ja.md)** で、Windows、macOS、Linux、Android、iPhone で動きます。

## はじめかた

root で使える Linux のサーバーが 1 台あれば、10 分で始められます。

**1. サーバーを起動する。** [最新のリリース](https://github.com/AFK-in-RL/tsubasa/releases/latest)から `tsubasa-tun` を取り、root で実行します。

```sh
export TSUBASA_PASSWORD='a long random secret'
tsubasa-tun -mode server -tun-addr 10.9.0.1/24 -gateway -fec -streams -multi
```

サーバーの事業者がファイアウォールを用意している場合は、そこで UDP の 15300 番を開けてください。

**2. 機器に渡すリンクを表示する。** 同じコマンドの最後に、サーバーのアドレスを付けて実行します。

```sh
tsubasa-tun -mode server -tun-addr 10.9.0.1/24 -gateway -fec -streams -multi -link 203.0.113.5
```

**3. [yamabiko](https://github.com/AFK-in-RL/yamabiko/blob/main/README.ja.md) を入れて**リンクを貼り付け、**運行開始** を押します。

これで完了です。サーバーをマシンと同時に起動させる、使う人ごとにパスワードを分ける、接続を切らずに更新するといったことは、[Running a server](docs/server.md)（英語）にあります。

## できること

- **失われたものを作り直します。** 余分に送ったパケットから、受け取る側が足りない分を計算します。余分に送る量はそのときの回線に合わせて決まり、きれいな回線ではほとんどゼロです。
- **複数の経路を同時に使います。** 1 つのセッションが複数のポートやアドレスを使い、両端がすべての経路を測って、成績の良いものを使います。
- **ダウンロードが速いままです。** TCP は yamabiko でいったん終わり、サーバーから改めて始まります。その間の損失で遅くなることはありません。
- **難しいネットワークも通ります。** ブラウザの HTTP/3 に見せる、TCP として送る、数パケットで接続を切られても続ける、といったことができます。[詳しく](docs/difficult-networks.md)（英語）
- **自分のマシンをつなぎます。** `http://nas.internal` や `ssh server` が、中央のサーバーなしで使えます。ルーターが許せば直接つながります。[詳しく](docs/machines.md)（英語）
- **動かしたまま更新できます。** 開いている接続は新しい版で続きます。
- **すべてを暗号化します。** 鍵交換は量子コンピュータにも耐えるように作られています。

## 文書（英語）

| したいこと | |
|---|---|
| サーバーを運用する | [Running a server](docs/server.md) |
| どこからでも自分のマシンに届くようにする | [Your own machines](docs/machines.md) |
| UDP が遅くされる、切られる、通らないネットワークで使う | [Difficult networks](docs/difficult-networks.md) |
| WireGuard やゲームなど、アプリケーション 1 つの UDP を運ぶ | [One application](docs/udp.md) |
| 遅い、つながらない原因を調べる | [Troubleshooting](docs/troubleshooting.md) |
| 仕組みと測定結果を知る | [How it works](docs/how-it-works.md)、[Measurements](docs/measurements.md) |
| 別の実装を書く | [The protocol](PROTOCOL.md) |
| 何をどう守るかを知る | [Threat model](THREAT-MODEL.md) |
| 変更点を見る | [Changelog](CHANGELOG.md) |

## プログラム

| | 動かす場所 | |
|---|---|---|
| [`yamabiko`](https://github.com/AFK-in-RL/yamabiko/blob/main/README.ja.md) | パソコン、スマートフォン、ルーター | アプリ。何をトンネルに通すかを決めます |
| `tsubasa-tun` | サーバー | yamabiko のサーバー。yamabiko ほど速くはありませんが、単独の VPN クライアントにもなります |
| `tsubasa-client`、`tsubasa-server` | 両端 | アプリケーション 1 つの UDP を運びます |
| `tsubasa-middle` | 途中のマシン | 通信を次へ渡します |

番号の最初の 2 桁が同じリリース（310 から 319）は互いにつながります。両端を更新すれば、新しい版の機能をすべて使えます。

## コミュニティ

質問や雑談：<https://t.me/tsubasahub>。リリースのお知らせ：<https://t.me/tsubasafly>。
不具合：[issues](https://github.com/AFK-in-RL/tsubasa/issues)。セキュリティ：[SECURITY.md](SECURITY.md)（英語）。

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/AFK-in-RL/tsubasa/stats/stars-dark.svg">
  <img src="https://raw.githubusercontent.com/AFK-in-RL/tsubasa/stats/stars.svg" alt="tsubasa: stars and forks over time" width="100%">
</picture>

tsubasa が役に立ったら、Solana の USDT または USDC を `AQ4poB1f5ur8Q2AaRPVoMwq5ZkTLGYBMy7HPe3DW3YwQ` に送ることができます。お礼として受け取るもので、サポートや商用ライセンスの対価ではありません。

## ライセンス

[PolyForm Noncommercial 1.0.0](LICENSE)。ソースは公開されていて、非商用の目的なら自由に使い、変え、渡すことができます。会社の中での利用も含め、商用には作者のライセンスが必要です。issue で問い合わせてください。渡すときは、ライセンスと [NOTICE](NOTICE) の表示を添えてください。

作者はほかのライセンスでは公開していません。MIT、GPL、AGPL と書かれた複製があっても、その権利は得られません。変更を送った場合は、作者がこのライセンスとそのほかの条件で配布することに同意したものとします。使っているライブラリにはそれぞれのライセンスがあり、各リリースの `THIRD-PARTY-LICENSES.txt` に一覧があります。
