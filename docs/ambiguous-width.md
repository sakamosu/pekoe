# 曖昧幅の文字の扱い(設計メモ)

issue #85 の調査と案。段階 1(テストの土台)・段階 2(状態アイコンの置き換え)・段階 3(マスコットの置き換え)・段階 4(`[theme] ambiguous` と `wide` の表)・段階 5(ドキュメント)は済んだ(作業中の顔の吹き出しの泡 `° ·` だけは段階 3 の対象から外し、例外として残した。下の「段階 1 で決めたこと」〜「段階 4 で決めたこと」)。方針を決めるための材料として、今の使用箇所・代わりの文字・幅計算・検出・端末の事情を調べ、「決めること」ごとにおすすめを書く。数字は 2026-11 時点の main(`4c4a74c`)と、手元の Mac で測った結果。

## 要点(おすすめ)

1. 状態表示(状態アイコン・未読の印・マスコットの目と 1 セル表示)は、既定で曖昧幅(East Asian Width が A)の字を使わない。曖昧幅でなくても日本語フォントで全角に描かれる字があるので、置き換える字は EAW が N で、かつ下の表で崩れないと確かめたものにする
2. 枠線・ブロック要素と nerd font の私用領域は例外として許す。前者は主要な端末が自前で描き、後者はアイコンの後ろに必ず空白を置く(nerd font と端末がその空白まで使って描く前提で作られている)
3. 本文の記号(`· … → ← ×` など)は、端末が曖昧幅を 1 セルで数える普通の環境では置き換えない。端末が 2 セルで数える環境(経路 A)でだけ、ASCII を中心にした表に切り替える
4. 経路 A では、pekoe が描く字は置き換えで済ませ(枠線も ASCII にする)、置き換えられないエージェントの画面の取り込みだけ幅を 2 で数える
5. 設定は `[theme] ambiguous = "auto" | "narrow" | "wide"` にまとめる。`mascot.glyphs = "narrow"` は既定の表が崩れなくなるので不要になり、読むだけ読んで何もしない(`pekoe config check` で案内する)

## 2 つの経路

| | 端末の数え方 | フォントの描き方 | 症状 | 検出 |
| --- | --- | --- | --- | --- |
| A | 2 セル(iTerm2 の「Ambiguous characters are double-width」、WezTerm の `treat_east_asian_ambiguous_width_as_wide`、Windows Terminal の `compatibility.ambiguousWidth = "wide"`) | — | pekoe は 1 セルとして並べるので、カーソルが 1 字ごとにずれ、枠線・行末を含めて崩れる | CPR で測れる(今の `auto`) |
| B | 1 セル | 2 セル幅の字形(Moralerspace JPDOC など) | 字がはみ出す・隣のセルの背景で欠ける(目が大きな半円になる) | 端末からは測れない(下の「検出」) |

## 1. 今の使用箇所

テストを除く `internal/` と `cmd/` の Go のリテラル(文字列と rune。コメントは除く)と、埋め込みの `tapi.json`・`tips.toml` を走査し、`golang.org/x/text/width` で A と判定された字を出した(調べ方は末尾)。79 字。数は「リテラルの数」で、エージェントに渡す説明文や解析用の正規表現も含む。Web UI(`internal/daemon/webui`)はブラウザが描くので対象外。

| 区分 | 字 | 主な場所 | A のとき | B(JPDOC で測った字形)のとき | 影響 |
| --- | --- | --- | --- | --- | --- |
| 状態アイコン(unicode のセット) | `◆ ● ○ ◎ ▶ ⊙ ± ≡ …`、区切り `│` | `internal/theme/theme.go:220-223`(Sessions・Run・Wait・Idle・Unsent・Browser・Here・Issues・Diff・Changes・Pending・Sep) | 崩れる | `● ○ ◆ ◎ ≡ ±` がはみ出す。`▶ ⊙` は収まる | 大。セッション一覧の行頭で状態を見分ける字 |
| 状態アイコン(nerd のセット) | `●`(Unsent)、`▶`(Here)、`│`(Sep)と私用領域 25 字 | `internal/theme/theme.go:226-231` | 崩れる | `●` がはみ出す | 大 |
| ほかの状態表示 | `•`(未読の印)、`○`(レビューの見出し)、`●`(ロゴの点) | `internal/tui/view.go:324`、`review.go:638`、`render.go:304` | 崩れる | `● ○` がはみ出す。`•` は収まる | 中 |
| マスコット | 目と 1 セル表示の `• ●`(idle・work・done)、`˙`(Peek)、`╥`(ci_failed の目)、吹き出しの泡 `° ·`(泡は段階 3 で置き換えず、例外として残した) | `internal/mascot/tapi.json:17-26`、`mascot.go:306`、`internal/tui/tapi.go:380` | 崩れる(今は `auto` が ascii にする) | `●` がはみ出す(今の `narrow` の対象)。`• ˙ ° ·` は収まる。`╥` は JPDOC に無い | 大。顔は 1 か所の状態表示 |
| マスコットの輪郭 | `█ ▌ ▀ ▄`(`▐` と六分ブロックは N) | `tapi.json:9,13`、`mascot.go:101-105,349-382` | 崩れる(今は ascii の輪郭になる) | 端末が自前で描く | 中 |
| 本文の記号 | `·`(193 か所)、`…`(60)、`→`(32)、`←`(8)、`×`(7)、`—`(3)、`⇧`(3)、`↔`・`’`・`°`(各 1) | `·` は区切り(`view.go`・`dashboard.go`・`inbox.go`…)、`…` は `fit`(`render.go:16-21`。`ansi.Truncate(s, n, "…")` で切り詰める。呼び出しは 96 か所)と省略、`→ ←` は tips・ダッシュボード・CLI、`×` は寸法と閉じるボタン(`errcard.go`・`preview.go`) | 崩れる。`fit` の `…` は切り詰めた行すべてを 1 セル延ばすので、枠のある画面がほぼ全部ずれる | `… → ← × ±` がはみ出す(0.2〜0.5 セル)。`· — ˙ ° ’ ↔ ⇧` は収まる | A では大、B では小(次が空白なら読める) |
| 枠線・ブロック要素 | `─ ━ │ ┃ ┄ ┆ ┌ ┐ └ ┘ ┏ ┓ ┗ ┛ ├ ┤ ┼ ╭ ╮ ╯ ╰`、`▁〜▇ █ ▌ ▎ ▏ ▀ ▄` | `render.go:82-84`(箱)、`modals.go`、`errcard.go`、`markdown.go`(表)、`tour.go:496`、`render.go:245`(スパークライン) | 崩れる | 端末が自前で描く(下の「端末」) | A では大 |
| nerd font の私用領域 | U+E0B4・E0B6(キャップ)、U+E725〜F28B、U+F06A9 | `theme.go:226-231` | 端末による | nerd font の字形は 1.5 セルほど(後ろの空白まで使う作り) | 小(後ろが空白なら) |
| その他 | U+10EEEE | `internal/tui/kitty.go:200`。kitty の画像の置き場所を示す字で、字形は描かれない | — | — | なし |

曖昧幅でない(N)のに B で崩れる字もある。JPDOC で `⚠`(unicode の Warning)と `▱`(ダッシュボードの進み具合のバー)は全角の字形で、`▰` は入っていない(当時の `dashboard.go` のコメントは「N なので崩れない」としていたが、JPDOC では成り立たなかった。今はブロック要素の `▅ ▁` に替えた)。HackGen35 Console では `✓ ✗` が 1.4 セルにはみ出す。EAW だけでは B を防げない。

## 2. 代わりの文字の候補

各フォントの cmap と字形の外接矩形を fontTools で読み、字形の右端が 1 セル(`0` の送り幅)に収まるかを見た。`o` は入っていて 1 セルに収まる、数字ははみ出す右端(セル単位)、`-` はフォントに無い(端末やOSの代替フォントで描かれ、大きさは環境次第)。

- Menlo・SF Mono・Monaco・Apple Symbols は macOS のもの。DejaVu Sans Mono 2.37・Cascadia Mono 2407.24・JetBrains Mono・Noto Sans Mono は公式の配布物を取ってきて測った。Moralerspace Neon JPDOC・UDEV Gothic 35NF・HackGen35 Console は手元に入っているもの
- **Consolas は手元に無く、確かめていない**(Windows 専用。Windows Terminal の既定は Cascadia Mono)
- Ghostty の既定の JetBrains Mono はバイナリに埋め込まれているので、配布物の JetBrains Mono で代用した

今使っている字:

| 字 | EAW | Menlo | SF Mono | Monaco | DejaVu | Cascadia | JetBrains | Noto Mono | JPDOC | UDEV | HackGen35C |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `●` | A | o | o | - | o | o | o | o | 1.5 | o | o |
| `•` | A | o | o | o | o | o | o | o | o | o | o |
| `◆` | A | o | - | o | o | o | o | 1.5 | 1.6 | o | o |
| `○` | A | o | o | - | o | o | o | o | 1.5 | o | o |
| `◎` | A | o | - | - | o | o | o | o | 1.5 | o | o |
| `▶` | A | o | o | - | o | o | o | 1.5 | o | o | o |
| `⊙` | A | o | - | - | o | - | o | 1.6 | o | o | o |
| `≡` | A | o | - | o | o | o | o | o | 1.3 | o | o |
| `±` | A | o | o | o | o | o | o | o | 1.2 | o | o |
| `·` | A | o | o | o | o | o | o | o | o | o | o |
| `…` | A | o | o | o | o | o | o | o | 1.5 | o | o |
| `→` | A | o | o | o | o | o | o | o | 1.5 | o | o |
| `×` | A | o | o | o | o | o | o | o | 1.2 | o | o |
| `◉` | N | o | - | - | o | o | o | o | o | o | o |
| `◕` | N | o | - | - | o | o | o | o | o | o | o |
| `⨯` | N | o | - | - | o | o | - | - | o | - | o |
| `◦` | N | o | o | - | o | o | o | o | o | o | o |
| `✓` | N | o | o | - | o | o | o | - | o | o | 1.4 |
| `✗` | N | o | o | - | o | - | o | - | o | o | 1.4 |
| `⚠` | N | o | - | - | o | - | o | - | 1.6 | o | 1.6 |
| `▰` | N | o | - | - | o | o | - | 1.8 | - | - | o |
| `▱` | N | o | - | - | o | o | - | 1.8 | 1.5 | o | o |

候補(issue に挙がったものと、そのほか):

| 字 | EAW | Menlo | SF Mono | Monaco | DejaVu | Cascadia | JetBrains | Noto Mono | JPDOC | UDEV | HackGen35C | 向く用途 |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| `∙` U+2219 | N | o | o | o | o | o | o | o | o | o | o | `·` `•` の代わり。**N の点で、測った 10 書体すべてに入っていて収まる唯一のもの**。小さいので `●` の代わりには弱い |
| `◦` U+25E6 | N | o | o | - | o | o | o | o | o | o | o | `○`(Idle)の代わり |
| `▸` U+25B8 | N | o | o | - | o | o | o | o | o | o | o | `▶`(Here)の代わり |
| `◊` U+25CA | N | o | o | o | o | o | o | o | o | o | o | `◆`(Sessions)の代わり。10 書体すべてで収まる |
| `◉` U+25C9 | N | o | - | - | o | o | o | o | o | o | o | `●`(Wait・Unsent)、`◎`(Browser)、`⊙`(Issues)の代わり。SF Mono・Monaco に無い |
| `◕` U+25D5 | N | o | - | - | o | o | o | o | o | o | o | (今の wait の目) |
| `‣` U+2023 | N | o | o | o | o | - | - | o | o | - | o | 箇条書きの印 |
| `∓` U+2213 | N | o | o | o | o | - | o | - | o | o | o | `±` の代わりには形が違う。ASCII の `+-` か `Δ` を検討 |
| `≣` U+2263 | N | o | - | - | o | o | o | - | o | o | o | `≡`(Changes)の代わり |
| `∆` U+2206 | N | o | o | o | o | o | o | o | o | o | o | `±`(Diff)の代わり。差分(増分)の記号で、10 書体すべてで収まる。ギリシャ文字の `Δ` U+0394 は A なので使わない(段階 2 で測って足した) |
| `◔` U+25D4 | N | o | - | - | o | o | o | o | o | o | o | `…`(PR の CI 待ち)の代わり。時計の針のように読める。`◉` と同じく SF Mono・Monaco に無い(段階 2 で測って足した) |
| `≈` U+2248 | A | o | o | o | o | o | o | o | o | o | o | A なので使えない(段階 2 で測った) |
| `⋅` U+22C5 | N | o | - | - | o | - | - | - | o | - | o | 弱い(入っている書体が少ない) |
| `⋯` U+22EF | N | o | - | - | o | - | o | - | o | o | o | `…` の代わりには弱い |
| `➜` U+279C | N | o | - | - | o | - | o | - | o | o | o | `→` の代わりには弱い |
| `✕` U+2715 | N | o | - | - | o | - | o | - | - | o | 1.3 | 弱い |
| `✔ ✘` | N | o | - | - | o | - | - | - | o | - | 1.4〜1.5 | 弱い |
| `◘` U+25D8 | N | o | - | - | o | o | - | o | o | - | o | 弱い |
| `⊚` U+229A | N | o | - | - | o | - | - | 1.6 | o | - | o | 弱い |
| `🞄` U+1F784 | N | - | - | - | - | - | - | - | o | - | - | JPDOC 専用(今の `narrow`) |
| `⬤` `⬥` | N | - | - | - | - | o | - | - | o | - | - | 弱い |
| `⦁` `⏺` | N | - | - | - | - | - | - | - | - | - | - | 使えない |

読み取れること:

- 今使っている N のアイコンも書体の対応は弱い。`⎇ ⌖` は測った書体のどれにも無く(Apple Symbols にはあるが 2 セルほど)、`✎` は Menlo と DejaVu だけ、`⇄` は SF Mono・Monaco・Cascadia・JetBrains・Noto に無い、`↣` は Noto で 2 セル幅。`◌` は Monaco 以外で収まる。曖昧幅の置き換えとは別に、unicode のセットを見直すときの材料にする

- issue の候補 `∙ ◦ ◉ ◕ ⨯ ✓ ✗` のうち、そのまま既定にできるのは `∙`(全書体)と `◦`(Monaco 以外)。`◉ ◕` は SF Mono・Monaco に無い(Terminal.app の既定は SF Mono、Monaco は古い iTerm2 の既定)。`⨯` は JetBrains Mono(Ghostty の既定)・Noto・SF Mono に無いので、今の error の目 `⨯` もすでに代替フォント頼み
- `●` の代わりに「どの書体にもあって、大きくて、1 セルに収まる黒丸」は見つからなかった。状態アイコンは「`◉`(SF Mono では代替)」か「`∙`(小さい)」のどちらかを選ぶことになる。マスコットの目は表情の設計なので、マスコットの担当の判断にする
- Noto Sans Mono は `◆ ▶ ⊙ ▱` などを 2 セル分の送り幅で持っていて、日本語フォントでなくても B が起きる

## 3. 幅計算

pekoe の幅の数え方はすべて `charmbracelet/x/ansi` に集まっている。

- `lipgloss.Width`・枠線・`Place`・`JoinHorizontal` などは `ansi.StringWidth`。pekoe の `w()`(`internal/tui/render.go:14`)、`fit`(`…` を付けて切る)と `clip`(`…` なしで切る。`render.go:29-34`)も同じ。bubbletea の描画(`standard_renderer.go`)も行を `ansi.StringWidth` / `ansi.Truncate` で端末の幅に切る
- `ansi.StringWidth` は書記素ごとに `clipperhouse/displaywidth` で数える。曖昧幅を 2 にするのは `displaywidth.Options.EastAsianWidth`。x/ansi はこれを**パッケージ内の変数に持ち、`init` で環境変数 `RUNEWIDTH_EASTASIAN` を読んだときだけ true にする**(`x/ansi@v0.11.8/method.go`)。外から切り替える API は無い
- `go-runewidth` は x/ansi の `StringWidthWc` 経由でだけ入っていて、こちらも x/ansi 自前の `Condition`(同じ環境変数)を使う。runewidth の `DefaultCondition` はロケールが `ja_JP` だと曖昧幅を 2 にするが、pekoe からは使われていない
- `rivo/uniseg` は `withCursor`(`view.go:723`)で使っていて、公開の変数 `uniseg.EastAsianAmbiguousWidth` で実行中に切り替えられる

手元で実測した(`LANG=ja_JP.UTF-8`):

| | `●` `·` `→` `─` `█` 私用領域 | 角丸の枠 `ab` |
| --- | --- | --- |
| 既定 | `ansi.StringWidth` = 1、`lipgloss.Width` = 1、`uniseg` = 1、`runewidth.StringWidth`(DefaultCondition)= 2 | 4 |
| `RUNEWIDTH_EASTASIAN=1` | `ansi` = 2、`lipgloss` = 2、`uniseg` = 1 のまま | 6(枠線も 2 と数える) |

つまり「曖昧幅を 2 と数える」ことは環境変数 1 つで pekoe 全体に効くが、`init` で読むので、CPR で測った結果に合わせるには測ってから自分を exec し直すしかない。もう一つの問題は、pekoe が枠を手で組み立てている箇所(`errcard.go:153`・`view.go:978` の `"╭" + strings.Repeat("─", n) + "╮"`、ツアーのカードの `inner := width - 4` など)が「枠線は 1 セル」を前提にしていること。枠線を 2 と数えるなら、これらを全部直すことになる。

エージェントの画面の取り込み: プレビューは `tmux capture-pane -p -e` の行を `clip` で切って並べる(`view.go:700` 付近。`…` は付けない)。tmux は曖昧幅を utf8proc か libc の `wcwidth()` で 1 と数え、エージェント(Claude Code の `●` など)もその前提で画面を作る。A の端末ではこの取り込んだ行が 1 字ごとにずれるが、中身はエージェントのものなので置き換えられない。pekoe にできるのは、行を 2 で数えて切り、枠を押し出さないことだけ。tmux 3.6 の `codepoint-widths` で tmux 側の数え方を変えることもできるが、エージェントのレイアウトとずれる(手元の tmux は 3.5a で、この設定は無い)。

## 4. 検出

調べた時点の `auto`(`internal/mascot/detect.go`。段階 4 で `internal/ambiguous` に移した。下の「段階 4 で決めたこと」): TUI が端末を取る前に、行頭で `●` を出して `ESC[6n` で桁を聞き、3 桁目以降なら曖昧幅が広い(A)とみなす。300ms で返事が無ければ判定しない。結果は `[mascot] glyphs` の `auto` だけに効き、マスコットを ascii にする。ダッシュボードの絵(`dashGlyphs`)もこれを見ているが、アイコンセット・本文・枠線は変わらない。設定の再読み込みでは測り直さない(TUI が端末を持っているため)。

B を自動で見分けられるか:

- CPR は端末の数え方しか返さない。B は端末が 1 と数えるので CPR では測れない
- 主要な端末の公式資料に、グリフを描いた幅を返す仕組みは見つからなかった。取れるのは kitty の XTGETTCAP でフォント名(`font_family`)、iTerm2 の `OSC 1337 ; ReportCellSize` でセルの寸法まで(出典は次節)
- フォント名が取れても、そのフォントを探して cmap と字形を読み、代替フォントの選ばれ方まで真似る必要がある。kitty 以外ではフォント名も取れない(Ghostty は `ghostty +show-config` で設定は読めるが、端末の外から読むことになる)。費用に見合わないので、自動判定はしない

結論: B は検出しない。既定の表を B でも崩れない字にして、設定なしで済むようにする。

## 5. 端末

| 端末 | 曖昧幅を 2 にする設定 | 枠線・ブロックを自前で描くか | 私用領域(nerd font) | 出典 |
| --- | --- | --- | --- | --- |
| Ghostty | 無い(設定の一覧に ambiguous が無い。`grapheme-width-method` は書記素の数え方) | 描く。1.2.0 のリリースノートで U+2500–25FF の範囲、U+1FB00–1FBFF(六分ブロック)などを自前のスプライトで描くとしている。切る設定は無い | 次のセルが空白なら 2 セルまで広げて描く。1.2 から nerd font の字形をセルに合わせて縮める | [設定](https://ghostty.org/docs/config/reference)、[1.2.0](https://ghostty.org/docs/install/release-notes/1-2-0)、[cell.zig の constraintWidth](https://github.com/ghostty-org/ghostty/blob/main/src/renderer/cell.zig) |
| kitty | 無い | 描く(罫線・Symbols for Legacy Computing・Powerline)。太さは `box_drawing_scale` | 後ろが空白なら 2 セルで描く。`narrow_symbols` で字ごとに止められる | [kitty.conf](https://sw.kovidgoyal.net/kitty/conf/)、[changelog](https://sw.kovidgoyal.net/kitty/changelog/)、[FAQ](https://sw.kovidgoyal.net/kitty/faq/) |
| Rex(Superlogical) | 未確認 | 六分ブロックは描く(実機)。枠線・ブロック要素は未確認。描画は libghostty で、ユーザーの実機(macOS の Rex 1.0.0、build 2275)で六分ブロックの丸い顔(`[mascot] shape = "round"`)が正しく描かれた。公式の資料では未確認。子のシェルには `TERM_PROGRAM=rex`・`TERM=xterm-256color` が付き、`GHOSTTY_RESOURCES_DIR` は空(実機で確認) | 未確認 | 実機での確認のみ(公式の資料は未確認) |
| WezTerm | `treat_east_asian_ambiguous_width_as_wide`(既定 false)。nightly の `cell_widths` で字ごとにも | `custom_block_glyphs`(既定 true。U+2500・U+2580・U+1FB00 の各ブロック、点字、Powerline) | `allow_square_glyphs_to_overflow_width`(既定 `WhenFollowedBySpace`) | [ambiguous](https://wezterm.org/config/lua/config/treat_east_asian_ambiguous_width_as_wide.html)、[custom_block_glyphs](https://wezterm.org/config/lua/config/custom_block_glyphs.html)、[overflow](https://github.com/wezterm/wezterm/blob/main/docs/config/lua/config/allow_square_glyphs_to_overflow_width.md) |
| iTerm2 | 「Ambiguous characters are double-width」(既定値は資料に無く、未確認) | 罫線とブロック要素は常に自前(ソース)。「Use built-in Powerline glyphs」。六分ブロックは未確認 | 資料に無い(未確認) | [Profiles > Text](https://iterm2.com/documentation-preferences-profiles-text.html)、[iTermBoxDrawingBezierCurveFactory.m](https://github.com/gnachman/iTerm2/blob/master/sources/Drawing/iTermBoxDrawingBezierCurveFactory.m) |
| Alacritty | 無い(文字幅の設定自体が無い) | `font.builtin_box_drawing`(既定 true。U+2500–259F、U+1FB00–1FB3B、Powerline の一部)。六分ブロックは 0.13.2 から(CHANGELOG「Use built-in font for sextant symbols from `U+1FB00` to `U+1FB3B`」)。版を示す環境変数は無く、`ALACRITTY_WINDOW_ID` を付け、`TERM` は terminfo があれば `alacritty` | 資料に無い(未確認) | [設定](https://alacritty.org/config-alacritty.html)、[CHANGELOG](https://github.com/alacritty/alacritty/blob/master/CHANGELOG.md)、[tty/unix.rs](https://github.com/alacritty/alacritty/blob/master/alacritty_terminal/src/tty/unix.rs) |
| Windows Terminal | `compatibility.ambiguousWidth`(`narrow` 既定 / `wide`。1.25 から、安定版は v1.25.2733.0) | `builtinGlyphs`(既定 true。罫線・ブロック・Powerline・legacy computing) | 未確認 | [v1.25.2733.0](https://github.com/microsoft/terminal/releases/tag/v1.25.2733.0)、[profiles.schema.json](https://github.com/microsoft/terminal/blob/main/doc/cascadia/profiles.schema.json) |
| VTE(GNOME Terminal・Ptyxis など) | 未確認 | 描く。罫線・ブロック要素と、0.60.0 から U+1FB00–1FBAF(六分ブロックを含む。コミット `e1162ba5`「draw: Enable unicode 13 legacy terminal characters」)。今の `minifont.cc` も `case 0x1fb00` … `0x1fb3b` を `sextant()` で描く。切る設定は無い。子に `VTE_VERSION`(0.60.0 → `6000`)を付ける。Ptyxis もエージェント経由で付ける | 未確認 | [minifont.cc](https://gitlab.gnome.org/GNOME/vte/-/blob/master/src/minifont.cc)、[e1162ba5](https://gitlab.gnome.org/GNOME/vte/-/commit/e1162ba50d9e)、[spawn.cc](https://gitlab.gnome.org/GNOME/vte/-/blob/master/src/spawn.cc)、[ptyxis-client.c](https://gitlab.gnome.org/chergert/ptyxis/-/blob/main/src/ptyxis-client.c) |
| Konsole | 未確認 | 描く。U+2500–259F と、22.04.0 から U+1FB00–1FB8B(`isLegacyComputingSymbol`。コミット `bcd83d81`)。プロファイルの「Use line characters contained in font」(`UseFontLineChararacters`、既定 false)を入れるとフォントに任せる。子に `KONSOLE_VERSION`(22.04.0 → `220400`)を付ける | 未確認 | [LineBlockCharacters.h](https://invent.kde.org/utilities/konsole/-/blob/master/src/characters/LineBlockCharacters.h)、[bcd83d81](https://invent.kde.org/utilities/konsole/-/commit/bcd83d81aa89)、[Profile.cpp](https://invent.kde.org/utilities/konsole/-/blob/master/src/profile/Profile.cpp)、[SessionManager.cpp](https://invent.kde.org/utilities/konsole/-/blob/master/src/session/SessionManager.cpp) |
| xterm | 未確認 | 六分ブロックを自前で描くという記述は見つからなかった(変更履歴に sextant・Legacy Computing・U+1FB00 の語が無い)。描かないとみなす | 未確認 | [xterm.log.html](https://invisible-island.net/xterm/xterm.log.html) |
| tmux | 専用の設定は無く、utf8proc か `wcwidth()` で決まる。3.6 から `codepoint-widths` で字ごとに上書き | — | — | [CHANGES](https://github.com/tmux/tmux/blob/master/CHANGES)、[utf8.c](https://github.com/tmux/tmux/blob/master/utf8.c) |

枠線とブロック要素は、Ghostty〜Windows Terminal のうち Rex を除く 6 つが既定で自前で描く(iTerm2 は六分ブロックだけ未確認。Rex は六分ブロックを実機で確かめただけで、枠線とブロック要素は未確認)。B の例外にしてよい。ただし A の端末(iTerm2・WezTerm・Windows Terminal で設定を入れたとき)では、自前で描いても 2 セルと数えるので崩れる。

マスコットの `shape = "auto"` は、六分ブロックを自前で描くと確かめた Ghostty・kitty・WezTerm・foot・Rex(実機での確認のみ)・Alacritty・VTE 0.60 以降・Konsole 22.04 以降を round にする(`internal/mascot/detect.go`。[mascot.md](mascot.md)「互換性とフォールバック」)。xterm と iTerm2(六分ブロックは未確認)は block のまま。Windows Terminal は `builtinGlyphs` が legacy computing を描くが、Linux の端末ではないので今回は判定に入れていない。

私用領域は、Ghostty・kitty・WezTerm が「後ろが空白なら 2 セルまで使って描く」作りで、nerd font の非 Mono 版も字形が 1.5 セルほどある(Hack Nerd Font で 1890/1233、JPDOC に入っている nerd の字形も 920/600)。Mono 版は 1 セルに収まる。

## 決めること

### (1) 本文の記号をどこまで対象にするか

| 案 | 内容 | 長所 | 短所 |
| --- | --- | --- | --- |
| a | 状態表示だけ置き換える。本文は今のまま | 変更が小さい。見た目がほぼ変わらない | A では本文と `fit` の `…` で全体が崩れたまま |
| b | 本文も既定で N の字か ASCII に置き換える | A でも B でも崩れない | `…` `→` を ASCII(`...` `->`)にすると見た目と幅が変わる。N の代わりの字は書体の対応が弱い(`⋯` `➜` は SF Mono・Cascadia・Noto に無い)。`·` の代わりの `∙` だけは全書体にあるが、そもそも `·` は B で崩れない |
| c | 既定は a。A と判定(または設定)したときだけ、本文・枠線を含めて A の字を一切使わない表に切り替える | 普通の環境の見た目を変えず、A で崩れない | 表を 2 つ持ち、テストで両方を守る |

おすすめ: **c**。B での本文の記号のはみ出しは 0.2〜0.5 セルで、次が空白なら読める。A では `fit` の `…` だけで枠のある画面が全部ずれるので、本文まで替えないと意味がない。

### (2) A のとき、幅を 2 として数えるか、置き換えるか

| 案 | 内容 | 長所 | 短所 |
| --- | --- | --- | --- |
| a | 幅計算を 2 にする(`RUNEWIDTH_EASTASIAN=1` を立てて exec し直す) | lipgloss・bubbletea・`w()`・`clip` に一度に効く。エージェントの画面の取り込みも正しく切れる | 枠線も 2 と数えるので、枠を手で組んでいる箇所(`render.go`・`modals.go`・`errcard.go`・`tour.go` …)を全部直すことになる。枠が 2 セル幅になり画面が狭くなる |
| b | pekoe が描く字をすべて置き換える(枠線は ASCII の `+ - |` かアイコンの ascii セット相当に) | 幅計算に触らない。今の `glyphs = "ascii"` の延長 | エージェントの画面の取り込みは置き換えられないので、プレビューの行がずれて枠を押し出す |
| c | b に加えて、`RUNEWIDTH_EASTASIAN=1` で exec し直す(pekoe の字はもう曖昧幅を含まないので、2 と数えて困るのは取り込んだ画面だけになる) | 自前の画面もプレビューも崩れない。枠の計算は直さなくてよい | 起動時の exec し直し(CPR → 環境変数を立てて `syscall.Exec`)。設定の再読み込みでは切り替えられない(今の `auto` と同じ)。変数は TUI から起こす子プロセス(エディタ、pekoe のサブコマンド、自動で起こすデーモンとその先の tmux・エージェント)にも伝わるので、exec し直した直後に `os.Unsetenv` で外す(x/ansi は `init` で読み終えているので外しても効き続ける) |

おすすめ: **c**。exec し直しを避けたいなら、プレビューの `clip` だけ自前の切り詰め(`displaywidth.Options{EastAsianWidth: true}` で数える)にする手もあるが、bubbletea の行の切り詰めには効かないので、exec し直しのほうが確実。

### (3) nerd font の私用領域

| 案 | 内容 | 長所 | 短所 |
| --- | --- | --- | --- |
| a | 例外として許す。アイコンの後ろは必ず空白にする(`theme.Prefix` で今もそうしている)のをテストで守る | nerd font と端末(Ghostty・kitty・WezTerm)の作りに合っている。1.5 セルの字形は後ろの空白に収まる | 空白を挟まない使い方を足すと崩れる(テストで防ぐ) |
| b | A の表では nerd を ascii(か曖昧幅を使わない unicode)のセットに落とす | A で崩れない | A の人は nerd のアイコンを使えない |
| c | nerd をやめる | — | 既定の `icons = "nerd"` の利用者の見た目が変わる |

おすすめ: **a + b**。nerd のセットにある私用領域でない曖昧幅の字(`Unsent ●`・`Here ▶`)は、unicode のセットと同じ置き換え(`◉`・`▸`)をする。区切りの `│` は枠線の例外。

## 設定の形と移行

```toml
[theme]
icons     = "nerd"   # nerd | unicode | ascii(今のまま)
ambiguous = "auto"   # auto | narrow | wide
```

- 置き場所は issue の案の `[ui]` ではなく `[theme]` をすすめる。字の表を選ぶ `icons` がすでにここにあり、新しい節を増やさずに済む(節を増やすと tips の網羅テストにも節が 1 つ増える)
- `narrow`: 端末が曖昧幅を 1 と数える。既定の表(状態表示に曖昧幅なし、本文・枠線・私用領域は許す)
- `wide`: 端末が 2 と数える。曖昧幅を一切使わない表(本文は `... -> <- x`、枠線は ASCII、アイコンは nerd でも ascii 相当、マスコットは今の ascii)にして、取り込んだ画面を 2 と数える
- `auto`: 今の CPR で決める。測れなければ `narrow`
- B(フォントだけが全角)のための値は置かない。既定の表で崩れないようにするのが方針で、本文の記号のはみ出しまで消したい人は `wide` を選べば消える(取り込んだ画面が少し早めに切れるだけ)

`mascot.glyphs` からの移行:

| 今の値 | これから |
| --- | --- |
| `auto` | 既定のまま。マスコットは `[theme] ambiguous` の結果(と `icons = "ascii"`)に従う |
| `unicode` | 意味は同じ(ascii に落とさない)。ただし既定の表の字になる |
| `narrow` | 読み続けるが何もしない(既定の表で `●` を使わなくなるので不要)。`pekoe config check` で「不要になった」と出す |
| `ascii` | そのまま(見た目の好みとして残す) |

`[mascot] glyphs` そのものを消すかは、`unicode` と `ascii` の選択肢を残す価値があるかで決める(今は残す案)。

検出できない B を「見て選んでもらう」画面(issue の方針 3)は、既定の表が崩れなくなれば要らなくなるので、最初はやらない。`wide` を B の人にもすすめたくなったら、ツアーの先頭に `● ◉ ∙` を並べる案を検討する。

## 実装の段階(PR の単位)

1. **テストの土台**(振る舞いは変えない): マスコットの spec、`IconSet` の unicode / nerd、未読の印などの既定の字に曖昧幅が入ったら落ちるテスト。枠線(U+2500–257F)・ブロック要素(U+2580–259F)・私用領域を許可リストに、今ある違反を「既知の違反」のリストに入れ、後の PR で減らす。曖昧幅でなくても日本語フォントで全角に描かれる字(`⚠ ▱ ▪`)は、EAW だけでは拾えないので、字ごとに確かめた許可リスト(この文書の表)にする案も合わせて決める(決めたことは下の「段階 1 で決めたこと」。禁止のリストにした)。`theme.Confetti` のテストが先例
2. **状態アイコンの置き換え**(済み。下の「段階 2 で決めたこと」): unicode / nerd のセットの `● ○ ◆ ◎ ▶ ⊙ ± ≡ …`(`…` は Pending)、未読の `•`(B では崩れないので `wide` の表だけでもよい)、ロゴの `●`、レビューの見出しの `○`、テスト実行中のバッジ `…test` の `…`、`⚠`。アイコンの後ろの空白のテスト
3. **マスコットの置き換え**(済み。下の「段階 3 で決めたこと」): 目と 1 セル表示の `● •`、`˙`、`╥`。吹き出しの泡 `° ·` は対象から外す(例外として残す)。`narrowGlyph` をなくし、`mascot.glyphs = "narrow"` を読むだけにする。チュートリアルのカードの顔をステップごとの表情に戻す。`docs/mascot.md` の互換性の表を書き直す
4. **`[theme] ambiguous` と `wide` の表**(済み。下の「段階 4 で決めたこと」): 検出を `internal/mascot` から、マスコット以外も使える場所に移す。本文の記号・枠線・アイコンを `wide` の表に切り替える仕組み(`fit` の `…` を含む)。`RUNEWIDTH_EASTASIAN` を立てて exec し直す。`pekoe config check`、tips、README の設定の説明
5. **ドキュメント**(済み): `docs/mascot.md`・`docs/ui-guidelines.md`・README を特定のフォントを前提にしない書き方に(JPDOC は例として残す)。(ダッシュボードのバーの `▰ ▱` は `▅ ▁` に替えて済み)。`docs/ui-guidelines.md` に「曖昧幅の字」の節(状態表示の字の選び方、`tx` と wide の表、外から来たものは替えない)を足した

1 は単独で入れられる。2 と 3 は互いに独立で、1 の既知の違反を減らす。4 は 2・3 の後(`wide` の表が置き換え後の字を前提にするため)。

### 段階 1 で決めたこと(テストの土台)

- 判定は `internal/glyphguard`(テストからだけ import するので、`golang.org/x/text/width` はバイナリに入らない)。ASCII・枠線(U+2500–257F)・ブロック要素(U+2580–259F)・私用領域は許す。それ以外で EAW が A の字と、下の「フォントで全角」の字を違反にする
- 対象: `theme.Icons` の nerd / unicode / ascii の全フィールド(`internal/theme/ambiguous_test.go`)、`tapi.json` の states・reactions・sprites と mascot.go・pr.go が入れる字(`Peek`・`Blink`・`CloudyEyes`・`Pearl`、両方の shape の輪郭。`internal/mascot/ambiguous_test.go`)、テスト実行中のバッジの `theme.TestRunningMark`(`…test`。theme のテストに入れた)、TUI が直に描く状態表示の `unreadMark`・`hunkOpenMark`・`logoDot`・`workBubbles`(`internal/tui/ambiguous_test.go`。直書きだった字を名前の付いた定数に出しただけで、見た目は変わらない)
- 今ある違反は各テストの既知の違反のリストに、消える予定の段階と一緒に入れた。リストに無い違反も、リストにあるのにもう使っていない字も落ちる
- `╥`(ci_failed の目)は A だが枠線の範囲なので許される。B では端末が自前で描くので崩れず、A の端末では段階 4 の `wide` の表(マスコットは ascii)で扱う。段階 3 で置き換えるかはマスコットの担当の判断
- 本文の記号(`·` `…` `→` など)・Markdown の `•`は対象にしない。本文は段階 4 の `wide` の表で扱う。ダッシュボードの進み具合のバー(工程表と直近の日のマージ数)は、`▰ ▱` が JPDOC で崩れた(`▱` が 1.5 セル、`▰` は代替フォント)ので、端末が自前で描くブロック要素の `▅ ▁` に替えた(`internal/tui` の `TestDashBarNotWide`)
- **曖昧幅でないのにフォントで全角に描かれる字**: EAW だけでは拾えないので、「2. 代わりの文字の候補」の表で測った結果から、字ごとのリストにする。状態表示の N の字を測って確かめた字だけに限る案(許可リスト)は、`⎇ ⌖ ✎ ⇄ ↣` など測っていない今の字が全部違反になり、新しい字を足すたびにフォントを測ることになるので取らない。禁止のリスト(`glyphguard.WideInFonts`)にする:
  - 禁止: `⚠`(JPDOC・HackGen35 Console で 1.6)、`▱`(JPDOC 1.5、Noto 1.8)、`▰`(Noto 1.8)、`⊚`(Noto 1.6)、`✕`(HackGen35 Console 1.3)、`✔ ✘`(同 1.4〜1.5)
  - 確かめて許す(`glyphguard.AllowedNarrow`): `✓ ✗`。はみ出すのは HackGen35 Console の 1.4 だけで、ほかの入っている書体では収まる。代わりの候補(`✔ ✘ ✕`)はどれも同じか悪く、アイコンの後ろには必ず空白がある(`theme.Prefix`)
  - 文書にある `▪` は表で測っていないので、どちらにも入れていない。使うときに測って足す
  - 新しい字を状態表示に使うときは、この文書の表で測ってから使う。測って崩れる字は `WideInFonts` に足す

### 段階 2 で決めたこと(状態アイコンの置き換え)

置き換えた字(旧 → 新)。どれも EAW が N で、「2. 代わりの文字の候補」の表の書体で、入っていれば 1 セルに収まる。`glyphguard.WideInFonts` の字は使っていない。

| 場所 | 旧 | 新 | 理由 |
| --- | --- | --- | --- |
| unicode の Sessions | `◆` | `◊` | 10 書体すべてに入っていて収まる。形(菱形)も同じ |
| unicode の Changes | `≡` | `≣` | 形が近い。SF Mono・Monaco・Noto には無く代替フォントで描かれる(タイトルの飾りなので許す) |
| unicode の Diff | `±` | `∆` | `±` に近い N の字は無い(`∓` は形も書体の対応も悪い)。差分の意味で、10 書体すべてで収まる |
| unicode の Browser・Issues | `◎`・`⊙` | `◉` | 文書のおすすめどおり。どちらもパネルのタイトルの飾りで、並んで出ることがない |
| unicode の Run・Wait | `●` | `◉` | 大きくて 1 セルに収まる黒丸は見つからなかった(「2.」の読み取れること)。小さい `∙` では状態が読みにくいので `◉`。Run と Wait を色で分けるのは今までどおり |
| unicode の Idle | `○` | `◦` | 白丸。Monaco 以外で収まる |
| unicode の Warning | `⚠` | `!` | `⚠` は N だが JPDOC・HackGen35 Console で 1.6(`WideInFonts`)。代わりの三角は書体の対応が弱いので ASCII。ascii のセット・ChangesReq と同じ字 |
| unicode・nerd の Here | `▶` | `▸` | 小さい三角。Monaco 以外で収まる |
| unicode・nerd の Unsent | `●` | `◉` | Run と同じ理由 |
| unicode の Pending(PR の CI 待ち) | `…` | `◔` | `…` に良い代わりは無い(`⋯` は書体の対応が弱い)。時計に見える `◔` にした。nerd は時計のアイコン(U+F017)なので意味がそろう |
| テスト実行中のバッジ(`theme.TestRunningMark`) | `…` | `~` | アイコンのセットによらない定数なので、どの書体・どのセットでも同じに出る ASCII にした。ascii のセットの Pending と同じ字。セッション一覧の test の列(`view.go`)の `…` も同じ定数にした |
| 未読の印(`unreadMark`) | `•` | `∙` | B では崩れないが A では崩れる。`∙` は 10 書体すべてで収まる唯一の N の点(段階 4 を待たずに替えた) |
| レビューの見出し(`hunkOpenMark`) | `○` | `◦` | Idle と同じ |
| ロゴの点(`logoDot`) | `●` | `◉` | Run と同じ |

- tapi の行の落ち着いた状態の印(パール、`mascot.Pearl`)はマスコットの字なので、段階 3 で `●` → `◉` に替えた(下の「段階 3 で決めたこと」)
- アイコンの後ろの空白: `internal/tui` の `TestIconsHaveSpaceAfter` が、nerd と unicode のセットでセッション一覧(TUI と `pekoe ls` の `theme.SessionLine`)と画面全体を描き、アイコン(区切り・キャップ・スピナー・ASCII を除く)の後ろが空白か行末であることを確かめる。これで見つかった 2 か所を直した: 衝突予報のタグ(`⚠2` → `! 2`。アイコンと数の間に空白)と、`pekoe ls` のテストのバッジ(`✓test` → `✓ test`。`~ test`・`✗ test` も同じ)
- Web UI(`internal/daemon/webui`)はブラウザが描くので変えていない(Web の `look` の字はセットの字をそのまま使うので、wait などは `◉` になる)。nvim のプラグイン(`nvim/lua/pekoe`)の `◆ Sessions`・`…test` は TUI の外なので、この段階では変えていない

### 段階 3 で決めたこと(マスコットの置き換え)

既定の表(`mascot.glyphs` が auto・unicode)のマスコットの字に曖昧幅が無くなった。`internal/mascot/ambiguous_test.go` の既知の違反は空。例外は TUI が顔の横に描く吹き出しの泡 `° ·` で、置き換えずに残す(下の表。`internal/tui/ambiguous_test.go` の既知の違反に残る)。

| 場所 | 旧 | 新 | 理由 |
| --- | --- | --- | --- |
| work の目 | `● ●` | `◉ ◉` | `●` の代わりになる「全書体にあって大きい黒丸」は無い(「2.」の読み取れること)。大きさの近い `◉` にした。SF Mono・Monaco に無いのは、今の wait の `◕` と同じ |
| idle の目 | `• •` | `∙ ∙` | 測った 10 書体すべてで収まる唯一の N の点。work の `◉` と大きさで見分けがつく |
| 1 セルの work・done | `●` | `◉` | 目の片方と同じ字 |
| 1 セルの idle | `•` | `∙` | 同上 |
| 1 セルの wait | `◉` | `◕` | 曖昧幅ではないが、work が `◉` になったので、色なしでも work と見分けられるよう wait の目の字にした |
| wait のチラ見(`Peek`) | `˙ ˙` | `' '` | `˙` に近い N の字(`⸳` など)は測った書体にほとんど無いので ASCII にした |
| tapi の粒(`Pearl`。Sessions の tapi の行の落ち着いた状態) | `●`(narrow は `🞄`) | `◉` | work の目と同じ |
| ci_failed の目 | `╥ ╥` | 替えない | 罫線の範囲で、B では端末が自前で描く。A の端末では段階 4 の `wide` の表(マスコットは ascii の `T T`)で扱う |
| 作業中の顔の吹き出しの泡(`workBubbles`) | `· ° °` | 替えない(例外) | 曖昧幅だが、表示が崩れたという報告が無いので残す。B(JPDOC)では収まり、A の端末では `auto` がマスコットを ascii(`. o O`)にする。`internal/tui/ambiguous_test.go` の既知の違反に、例外として残したことを書いて入れたまま |

- `narrowGlyph` をなくした。`mascot.glyphs = "narrow"` は読み続け(`pekoe config check` も通る)、`DetectGlyphs` で `unicode` として扱う(段階 4 で `auto` と同じにした)。`auto`(CPR で広いと測れば ascii)と `ascii` の動きは変えていない。`config check` で「不要になった」と出すのは段階 4(済み)
- チュートリアルのカードの顔を、ステップごとの表情(`tourStep.mood`)に戻した。`^ ^` に固定していたのは、`●` `•` が B で崩れたため
- 残り: `internal/tips/tips.toml` の `mascot-glyphs` と README の `[mascot] glyphs` の説明はまだ narrow を「● を 🞄 に替える」と書いている(段階 4 で直した)。Web UI の tapi chat の顔(`internal/daemon/webui/app.js`)はブラウザが描くので対象外で、`● ●` `• •` のまま

### 段階 4 で決めたこと(`[theme] ambiguous` と `wide` の表)

設定は「設定の形と移行」のとおり `[theme] ambiguous = "auto" | "narrow" | "wide"`(既定 auto。`pekoe config check` が値を確かめ、`config show` は auto と出す)。

**判定と exec し直し**(`internal/ambiguous`。CPR と termios は `internal/mascot` から移した)

- TUI(`pekoe` と `pekoe review`)は、端末を取る前・pekoed につなぐ前に `ambiguous.Setup` を呼ぶ。`auto` は今までと同じ CPR(行頭に `●` を出して `ESC[6n`、300ms)で測り、答えが無ければ narrow。`narrow` と `wide` は測らずに従う
- wide のときは `RUNEWIDTH_EASTASIAN=1` と目印の `PEKOE_AMBIGUOUS_REEXEC=1` を足して自分を `syscall.Exec` する。元の環境に同じ名前があれば先に除く(同じ名前が 2 つあると先のものが勝つため)
- exec し直したプロセスは目印を見て、2 つを `os.Unsetenv` で外す(x/ansi は `init` で読み終えているので効き続ける)。測り直さない。外したあとに起こすもの(自動で起こす pekoed とその先の tmux・エージェント、エディタ)には伝わらない
- 人が自分で `RUNEWIDTH_EASTASIAN=1` を立てていたとき(起動した時点で幅の関数がすでに 2 と数える)は、設定によらず wide の表にする。exec はせず、変数も外さない(本人の環境なので)。手で組んだ枠が 1 セルを前提にしているので、2 と数えるなら表も wide でないと崩れる
- exec に失敗したら、wide の表だけで続ける(取り込んだ画面は 1 と数えたまま)
- 設定の再読み込みでは切り替えない。TUI を開き直すと効く(tip にも書いた)
- CLI(`pekoe ls` など)と `pekoe --help` の tapi は測らない。`ambiguous = "wide"` と書いたときだけ、アイコンと tapi を ascii にする。CLI の本文の記号は置き換えない(行ごとの出力で、枠を組まないため)

**wide の表**(`ambiguous.Table`。値はすべて ASCII)

| 区分 | 字 → 置き換え |
| --- | --- |
| 本文の記号 | `·` → `-`、`…` → `...`、`→` → `->`、`←` → `<-`、`↔` → `<->`、`×` → `x`、`— –` → `-`、`⇧` → `Shift+`、ほかに `° ’ ‘ “ ” • ● ○ ◆ ▶ ± ≡ ˙` |
| 枠線 | `─ ━ ┄ ┅ ┈` → `-`、`│ ┃ ┆ ┇ ┊` → `|`、角・分岐・交差 → `+`、`╥` → `T`。1 対 1(枠を手で組む箇所がセルを数えているため) |
| ブロック要素 | スパークラインの 8 段 `▁▂▃▄▅▆▇█` → `_.:-=+*#`(高さの順を保つ)、`▏ ▎ ▍ ▌` → `|`、`▀` → `"`。ダッシュボードのバー `▅ ▁` は `= _` |
| アイコン | `theme.IconsName` が ascii を返す(`icons`・`$PEKOE_ICONS` によらない。nerd の私用領域も曖昧幅なので) |
| マスコット | `mascot.glyphs = "auto"` は ascii。`unicode` / `ascii` を明示したときはそれに従う(「設定の形と移行」の表の `unicode` の行) |
| `fit` の切り詰め | `...` |

- `·` は `.` でなく `-` にした。区切りとして読め、文末の `.` と紛れない
- 作業中の顔の泡 `· ° °` は、wide ではマスコットが ascii(`. o O`)になるので出ない

**置き換えの仕組み**

- TUI(`internal/tui`)の文字列リテラルのうち曖昧幅の字を含むもの(約 340 か所)を `tx()` に通した。`tx` は既定の表では何もしない。置き換えは測る前(`w`・`fit`・lipgloss の前)に起きるので、`...` のように幅が変わる字も枠の計算に入る。定数とパッケージ変数(ダッシュボードのバー・トースト・チュートリアルの文など)は使う場所で `tx` に通す。TIPS の本文も表示するときに通す
- 外から来たもの(エージェントの画面・差分・報告・issue の本文など)には `tx` をかけない。差分の `…` を `...` と見せると中身を取り違える。wide では幅の関数がそれを 2 セルと数えるので、端末(経路 A)と食い違わず、枠を押し出さない(エージェントの画面は行の途中で切れる)
- マスコット(`internal/mascot`)が出す本文(`FitBanner` の `…`、Sessions の tapi の行の `idle · …`)も同じ `ambiguous.Text` に通した
- Web UI(ブラウザが描く)と nvim のプラグインは対象外

**テスト**

- `internal/ambiguous`: 表の値が ASCII で、枠線・ブロックは 1 対 1 であること、`Decide`(設定・目印・人が立てた変数・測った結果の組み合わせ)、`ExecEnv`(既存の値を除いて足す)、exec し直したプロセスが 2 つの変数を外すこと
- `internal/tui` の `TestWideLiteralsWrapped`: 曖昧幅の字を含むリテラルが `tx` を通るか例外の表(理由つき)にあり、その字が wide の表にあること。新しく `·` や `─` を `tx` なしで書くと落ちる
- `internal/tui` の `TestWideScreens`: wide の表で、チュートリアルの全ステップのサンプル画面(Sessions・ダッシュボード・受信箱・PR・レビューなど)・メイン画面・ヘルプ・狭い画面を描き、曖昧幅の字が 1 つも無いこと(`glyphguard.BadWide`。既定の表と違い、枠線・ブロック要素・私用領域も許さない)
- `internal/theme` の `TestIconsWide`、`internal/mascot` の `TestFaceWide`: アイコンと tapi が wide の表で曖昧幅の字を使わないこと
- `internal/config`: `theme.ambiguous` の値の確かめと、`mascot.glyphs = "narrow"` の案内

**`mascot.glyphs = "narrow"`**: 読み続けて何もしない(auto と同じ。段階 3 では unicode に固定していたが、それだと wide の表で tapi が曖昧幅の輪郭のまま描かれるので auto にした)。`pekoe config check` が「no longer needed」と出し、端末が 2 セルで数えるなら `[theme] ambiguous = "wide"` と案内する。tips の `mascot-glyphs` を書き直し、`theme-ambiguous` を足した(`[theme]` は tip を持ったので `NoTip` から外した)。

## 付録: 調べ方

いずれも使い捨てのスクリプト(リポジトリには入れていない)。

- 使用箇所: `go/parser` でテスト以外の `.go` を読み、文字列と rune のリテラル(コメントは除く)を取り出し、`tapi.json`・`tips.toml` は行ごとに、`golang.org/x/text/width.LookupRune(r).Kind() == width.EastAsianAmbiguous` の字を場所と一緒に出した
- フォント: fontTools で `getBestCmap()` と字形の外接矩形(`BoundsPen`)を読み、右端 ÷ `0` の送り幅を出した。1.05 以下を「収まる」とした。端末が字形を縮めるか(Ghostty は nerd font の字形を縮める)はこの数字に入っていない
- 幅計算: pekoe と同じ版の依存(x/ansi v0.11.8、lipgloss v1.1.0、uniseg v0.4.7、go-runewidth v0.0.24)で `ansi.StringWidth`・`lipgloss.Width`・`uniseg.StringWidth`・`runewidth.StringWidth` を、`RUNEWIDTH_EASTASIAN` あり・なしで比べた
