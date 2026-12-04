# 設定

README の「[設定](../README.ja.md#設定)」の詳しい版です。リポジトリごとの設定と `config.toml` のすべての節を、注釈付きで示します。

`~/.config/pekoe/repos/<repo-id>.toml`(repo-id は、origin の URL を正規化したものです。clone し直しても同じ設定が適用されます。`pekoe init` で下書きできます):

```toml
agent = "claude"                  # 既定のエージェント

[worktree]
copy  = [".env*", ".envrc"]
clone = ["node_modules"]          # APFS クローン(cp -c)
base  = "main"                    # 既定: origin の HEAD か main

[hooks]
setup    = ["mise install", "pnpm install --offline", "createdb app_{{slug}}"]
dev      = "pnpm dev --port {{port}}"
dev_stop = "docker compose down"  # pekoe が dev を止めるとき(pekoe dev・rm・dev 窓を閉じる・--kill-agents)と dev が自分で終わったとき
test     = "pnpm test"
teardown = ["dropdb app_{{slug}}"]

[env]
PORT = "{{port}}"
DATABASE_URL = "postgres:///app_{{slug}}"

[review]
gatekeeper = "claude -p '危ない箇所を path:line: text で挙げて'"   # diff を stdin で受ける
required = true                   # マージに独立レビューの合格を要るとするか(既定 true)。false で不要

[merge]
method = "merge"                  # 受信箱で merge と答えたときの pekoed のマージの方法: merge | squash | rebase

[watch]                           # issue 監視モード(下の「issue 監視モード」)。既定はオフ
enable       = true
labels       = ["agent-ready"]    # 反応するラベル(どれか 1 つ。既定 agent-ready)
every        = "5m"               # ポーリングの間合い(既定 5m、下限 1m)
max_per_poll = 1                  # 1 回のポーリングで作るセッションの数(既定 1)
max_running  = 2                  # 監視モードが作って作業中・queued のセッションの上限(既定 2)
```

変数は `{{slug}}` `{{branch}}` `{{port}}` `{{path}}` `{{repo}}` です。setup は順に実行し、失敗したらそこで止めて、左ペインに赤で表示します。`[hooks]` のコマンドに値を埋め込むとき、シェルが特別に扱う文字(空白・`$`・`` ` ``・`;` など)を含む値は、単引用符で囲んで 1 語として渡します(`feat/x` のような普通の値は、そのままです)。必要なときは pekoe が囲むので、**`{{…}}` を自分で引用符で囲まないでください**(`createdb "app_{{branch}}"` ではなく、`createdb app_{{branch}}` と書きます。二重引用符の中では、単引用符が効きません)。ブランチ名に、シェルが特別に扱う文字(`$` `(` `)` `;` `|` `{` `}` 空白など)が含まれていると、`pekoe new` が拒否します。`[env]` の値には、引用符を付けません。

`[review] required = false` のリポジトリでは、マージの根拠に独立レビューの合格を求めません。レビューの記録がなければ「不要」として扱い(工程表の review は薄い `-`、Web UI と GUI では `–`)、合格の後に PR の HEAD や差分が変わっても再レビューを求めません。ただし、レビューを頼んだ回は別で、最新のレビューがレビュー中(pending)か不合格(fail)の間はマージ可になりません。書いていなければ `true`(必須)です。設定は毎回読み直すので、すぐに効きます。ファイルが読めない・壊れているときは、必須として扱います。エージェントが自分の条件を緩められないように、この設定はリポジトリの中のファイルには置けません。作業セッションのエージェントは、`pekoe --json ls` の `review_required` で必須かどうかを知ります。`[hooks] test` が空のまま `false` にすると、land でもテストが走らず自動の歯止めがほとんどなくなるので、`pekoe config check` が警告します。

`[worktree] copy` / `clone` のファイルは、本体のチェックアウトから持ってきます。そこで何にも一致しないパターンと、0 バイトのファイルは警告になります。警告は、`pekoe new` と New session の画面の env の行の下、`pekoe --json ls` の `warnings`、エージェントのパネルのタイトルの「N warnings at creation」に表示されます。セッションはそのまま作られます。

`dev` は tmux の専用の窓で、pekoed の sandbox の中で動きます。出力は、エスケープシーケンスを除いた形でファイルにも残ります(`pekoe --json ls` の `dev_log`。末尾は `pekoe dev --log` で読めます)。pekoed が止まっている間の出力は、窓にだけ残ります。`pekoe --json ls` の `dev` は、hook のプロセスが動いている間だけ true です。自分で終了すると false になり、`dev_exit` にどう終了したかが入ります(`status`・`signal`・`at`。pekoe が止めた場合は `stopped`、`[hooks] dev_stop` の結果は `dev_stop`)。`dev_stop` は、`dev` が自分のプロセスの外に立ち上げたもの(Makefile の `docker compose up -d` など)を後片付けするためのもので、pekoed が `dev` と同じ条件で(同じ worktree・環境変数・sandbox で)実行します。実行するのは、動いている hook を止めるとき(`pekoe dev`・dev 窓を閉じる・`x`・rm・マージ後の teardown・`pekoe daemon stop --kill-agents`)と、hook が自分で終了したときです(終了コードは問いません。途中で失敗した `make dev` も、コンテナを作りかけていることがあるためです。したがって、`dev` にはフォアグラウンドで動き続けるものを指定し、起動だけして終わるものは指定しないでください)。rm・マージ後の teardown・`--kill-agents` では、dev hook を起動したことがあり、かつ最後の `dev_stop` が成功していない(失敗した、または実行されなかった: 古い pekoed のときに hook が終了した、worktree がなかった)セッションで、もう一度実行します。一度も `dev` を起動していないセッションでは、実行しません。`dev_stop` が成功しないまま削除されたセッションのポートは、7 日間、ほかのセッションに割り当てません(`dev` が残したものが、そのポートを基に決めたポート(+20000 の Postgres など)を使い続けているかもしれないためです)。`pekoe rm` がそのことを知らせ、7 日たつと自動で解除されます(それまでに、残ったものを `docker compose -p <project> down` などで片付けてください)。`dev_stop` のないリポジトリでは、ポートを避けません。単なる `pekoe daemon stop` は dev server を動かしたままにするので、`dev_stop` も実行しません。`teardown` は、これまでどおり worktree の後片付け(rm とマージ後)に使います。`pekoe dev` が `[hooks] dev` を見つけられないときは、エラーにファイルの状況(ない・読めない・`[hooks]` の節がない・`[hooks]` にあるキー)を添えます。

`~/.config/pekoe/config.toml`(全体の設定です。`pekoe config edit` か TUI の `^q ,` で開けます。`pekoe config show` で、既定値を含めた現在の設定を確認できます):

```toml
animate = true              # 状態アイコンのアニメーション
[http]
port = 47777                # Chrome 拡張用(127.0.0.1)
[ports]
base = 3001                 # ポート台帳の開始番号
[keys]
prefix = "ctrl+q"           # 入力から抜けるキー: ctrl+ 英字(i・m を除く)・ctrl+@ \ ] ^ _・F1〜F20、それらや 1 文字への alt+。C-a / Ctrl+A / ^a も ctrl+a と読む
[review]
surface = "nvim"            # nvim | tui
[picks]
auto_send = true            # 指示つきのピックを、ページのポートを持つセッションへすぐ送る
[web]                       # Web UI(make install WEB=1 のビルドのみ、docs/web.md)
enable        = true
allow_users   = ["you@github"]      # Tailscale のログイン名
allow_devices = ["iphone-15"]       # 任意。この端末だけに絞る
hostname      = "pekoe"             # tailnet のマシン名
confirm_tapi_send = true            # tapi への send の前に確認シート。false ですぐ送る(再起動は要らない)
[gui]                       # 127.0.0.1 のローカル GUI(pekoe gui、docs/gui.md)
enable      = true          # false で pekoe gui を断る。true でも最初の pekoe gui までは待ち受けない
port        = 0             # 0 で待ち受けを始めるたびに空いているもの。始めるときに読む(pekoe gui --stop の後の pekoe gui)
session_ttl = "12h"         # ブラウザのサインインは、操作しないままこの時間で切れる(画面の更新は数えない)
browser     = ""            # 開く macOS のアプリ(open -a)。例 "Safari"。空なら既定のブラウザ
[theme]
mode  = "auto"              # truecolor | ansi | none | auto
icons = "nerd"              # nerd | unicode | ascii
ambiguous = "auto"          # 端末が曖昧幅の字(● · ─)を何セルで数えるか: auto(TUI を開くときに測る) | narrow(1 セル) | wide(2 セル。枠線を + - |、記号を ... -> <- にし、アイコンと tapi は ascii。TUI を開くときに読む。docs/ambiguous-width.md)
[theme.colors]              # 役割単位で上書き(docs/ui-guidelines.md のトークン)
primary = "#ff87da"
[theme.ansi]                # mode = "ansi" のときの役割ごとの色番号(0〜255。docs/ui-guidelines.md)
primary = 5
[mascot]                    # マスコット tapi(docs/mascot.md)
shape   = "auto"            # auto | round(六分ブロック) | block(四分ブロック)
glyphs  = "auto"            # auto([theme] ambiguous が wide なら ascii) | unicode | ascii(narrow は以前の値で、もう要らない。auto と同じ)
palette = "dark"            # dark(ミルキーな粒。暗い背景向け) | light(キャラメル色の粒。明るい背景向け)
splash  = true              # 起動時のスプラッシュ
sleep_after = "3m"          # 全セッションが idle でキー入力もなくこれだけ経つと tapi が眠る(下限 10s)
[mascot.colors]             # hi / bd / sh / eye を上書き
bd = "#e4c49a"
[agents.claude]
sandbox = true              # Claude Code に pekoe の sandbox の設定(--settings)を渡す。false で渡さない
model   = "claude-opus-5-5" # 起動のたび(新規・resume・R・tapi)に --model で渡す。無ければ ~/.claude/settings.json に従う
effort  = "medium"          # --effort で渡す: low | medium | high | xhigh | max
[agents.codex]              # Claude Code 以外のエージェント(sandbox の設定は渡さない)
command = "codex"
trust   = true              # 起動のたびに worktree を信頼済みフォルダとして渡す(-c)。false で渡さない
allow   = "y"
deny    = "n"
[tapi]                      # tapi chat(TUI の t)
agent = "claude"            # [agents.*] の名前。claude 以外は --add-dir なし(cwd だけ)
[orchestrator]              # 統括役としての tapi(docs/orchestration.md)
notify = "escalate"         # tapi の許可待ちと受信箱の問いを、セッションの wait と同じに知らせる(トースト → 点滅 → OS 通知)| "quiet": 最下行・メッセージ行だけ
inbox_popup = true          # エージェントが答えを待つ新しい問いを、答える画面としてその場で前に出す(1 回だけ。esc / ↵ でスキップすると受信箱に残り ]a で答える)。notify = "quiet" では出さない
deliver = "off"             # "idle": tapi の手が空いたときに、任せたセッションの報告・failed・waiting・ci と受信箱の答えを 1 行で tapi の入力欄に送る(pekoe wait を使わないエージェント向け)。tapi chat に打っている間・許可ダイアログの間は送らず、tapi の pekoe wait が受け取るもの(受け取ったもの)も送らない。30 秒に 1 回まで
max_running = 0             # 同時に作業させるセッションの上限(creating・running・waiting)。超えた pekoe new は待ち行列に入り、古い順に始まる。0 は上限なし
[notify]                    # 待ちの知らせの間合い(セッションの wait。notify = "quiet" でなければ tapi と受信箱の問いも)
toast_for   = "5s"          # トーストを出しておく長さ(PR の反応も。下限 1s)
blink_after = "30s"         # 待ちがこれだけ続くと最下行の台詞が点滅する(下限 1s)
os_after    = "2m"          # 待ちがこれだけ続くと、ターミナルにフォーカスが無ければ OS の通知(下限 10s)
[pr]                        # pekoed がセッションの PR を見に行く間合い
poll_every  = "1m"          # 開いている PR ごとに、GitHub に問い合わせるのはこれに 1 回まで(下限 30s)
[cleanup]                   # pekoe cleanup / :cleanup
stale_after = "72h"         # 止まっている(done・idle・failed など)セッションを、状態が変わらずにこれだけ経ったら stale として出す(Go の duration)
[tips]                      # TIPS(4 の空き表示と tapi chat のあいさつ)
enable = true               # false で両方とも出さない
[sandbox]                   # worktree から来るコマンド([hooks]・門番)と pekoed の git を sandbox で動かす
enable = true               # false で sandbox なしに動かす(使えない環境では動かさない。git はそれでも動かす)
[voice]                     # 状態が変わったら tapi が喋る(macOS だけ。docs/voice.md)
enable = false              # 既定はオフ。オフの間は何も喋らず、backend も動かさず、何も鳴らさない
lang = "auto"               # auto(LC_ALL → LC_MESSAGES → LANG)| ja | en
backend = "say"             # "say"(同梱。macOS の say)か [voice.backends] の名前。PATH からは探さない
fallback = "say"            # backend が使えないとき。"" でフォールバックしない
synth_timeout = "10s"       # 外部の backend が 1 文の合成に使える時間(1s〜20s。say は 3 秒のまま)
focus_mode = "read"         # TUI で見ているセッション: read | narrate | mute(read は Claude Code の返事も読む)
background_mode = "narrate" # それ以外: read | narrate | mute
[voice.read]                # read で読む量(コード・表・URL・パスは飛ばす)
max_sentences = 5           # 1 メッセージで読む文の数(1〜50)
max_turn_sentences = 10     # 1 ターンで読む文の数(1〜100。これとは別に 800 文字まで)
skip = ["code", "table", "url", "path"]   # 読まずに飛ばすもの(既定はこの 4 つ。docs/voice.md)
[voice.phrases]             # 喋る文の上書き: wait done error ask idle_all と wait_many など({name} / {names})
wait = "{name}、確認待ちだよ"
[voice.backends]            # 外部の backend: 名前 = 絶対パス(か ~/ で始まるパス)。ここに書いたものだけを動かす
voicevox = "/opt/homebrew/bin/pekoe-voice-voicevox"
[voice.say]                 # 同梱の say の声。"" は Kyoko(無ければ最初の ja_JP の声)/ システムの既定の声
ja = "Kyoko"
```

時間の設定(`[notify]`・`[mascot] sleep_after`・`[pr] poll_every`・`[cleanup] stale_after`・`[gui] session_ttl`・`[voice] synth_timeout`)は、Go の duration(`30s`・`2m`・`1h30m`)で書きます。空の値や読めない値は既定値になり、下限より短い値は下限になります(`synth_timeout` は範囲の外なら既定値)。

保存した変更は、再起動なしで反映されます。pekoed は変更から 1 秒以内に `config.toml` を読み直し、TUI もそれに続きます。`[voice]` は節ごと読み直し、変わったら鳴っているものを止めて、今の状態から始め直します。例外は `[http] port`・`[web]`・`[sandbox]` で、`pekoe daemon restart` するまでは起動時の値のままです(TUI のメッセージ行と `pekoe daemon status` に、該当する設定の名前が表示されます)。ファイルを読めない場合、設定は前のままになり、TUI が理由を表示します。知らないキーや受け付けない値は、`pekoe config check` で確認できます([コマンド](commands.md))。

`[agents.<name>]` には、`command` `resume` `prompt`(`arg` | `paste`)`allow` `always` `deny` `hooks` `sandbox` `model` `effort` `trust` を書けます。`sandbox`(既定は `true`)は、`command` が `claude` で始まるものにだけ効きます([エージェントに pekoe を使わせるときの権限](agent-permissions.md))。`arg` は、最初のプロンプトを `--` の後ろに置いて渡します(`claude -- '<プロンプト>'`)。そのため、`-` で始まるプロンプトがオプションとして解釈されることはありません。`--` を受け付けないエージェントには、`paste` を使ってください。Claude Code の許可メニューへの回答としては、既定で `1`(許可)/ `2`(常に許可)/ `Esc`(拒否)を送ります。Claude Code の挙動が変わった場合は、`[agents.claude]` で直せます。

`trust`(既定は `true`)は、`command` が `codex` で始まるエージェントにだけ効きます。pekoe は起動のたび(新規・`open`・resume・R での再起動・デーモン再起動後の再開)に、そのセッションの worktree を Codex の信頼済みフォルダとして、その起動だけ渡します(`codex -c 'projects={"<worktree の実パス>"={trust_level="trusted"}}'`)。Codex はフォルダの信頼をパスごとに `~/.codex/config.toml` の `[projects."<パス>"]` で覚えますが、pekoe の worktree は毎回新しいパスなので、渡さないと Codex は起動のたびに最初に信頼の確認を出し、引数で渡した最初のプロンプトが届かずに終わります。pekoe は `~/.codex/config.toml` には書き込みません(`-c` の指定は、そこに書いてある projects に足されます)。信頼として渡すのは、人がそのリポジトリで Codex を動かすと決めたことです(Codex のセッションを作れるのは人だけで、トークンのない作成は sandbox の付かないエージェントを断ります)。**信頼済みのフォルダでは、Codex 側の既定の権限が上がることがあります**(Codex のバージョンと設定によります。信頼していないフォルダより、確認なしで編集・実行する範囲が広くなりえます)。worktree ごとに自分で確認したい場合は `[agents.codex] trust = false` で外せます(そのときは起動のたびに信頼の確認が出るので、最初のプロンプトは届かないことがあります)。なお Codex は `-c` があると共有のバックグラウンドサーバーを使わずに動きます(起動時の警告に出ます)。

`model` と `effort` は、Claude Code のエージェント(`command` が `claude` で始まるもの。ほかのエージェントでは無視されます)のモデルを固定します。pekoe は、起動のたび(新規・`open`・resume・R での再起動・デーモン再起動後の再開・tapi chat)に `--model <model> --effort <effort>` を付けます。**設定しておいてください。** 設定がないと、Claude Code 自身の既定(`~/.claude/settings.json` の `"model"`)に従いますが、このファイルは、どの Claude Code のセッションで `/model` を実行しても書き換わります。つまり、1 つのセッションを大きいモデルに切り替えただけで、その後に pekoe が起動するセッションが、すべてそのモデルになってしまいます。`model` を設定しておけば、セッションの中の `/model` は、そのセッションだけを(再起動するまで)切り替えます(R や resume では、設定したモデルをもう一度渡します)。pekoe が `~/.claude/settings.json` を書き換えることはありません。設定がないときに pekoe が既定のモデルを決めないのは、意図的なものです。どのモデルが使えて、どれだけ費用がかかるかは使う人が決めることですし、pekoe に組み込んだモデル名は、いずれ古くなります。そのため、推測で渡すよりも、Claude Code の既定に任せています。モデルは、`command` ではなく `model` に書いてください(`command = "claude --model …"` と `model` の両方を書くと、`--model` が 2 回渡ります)。`pekoe new --model M --effort E` で、1 つのセッションだけ上書きできます(resume や再起動の後も保たれます)。リポジトリは `repos/<name>.toml` の `agent` でエージェントを選ぶので、別のモデルで動かしたいリポジトリには、別名のエージェントを定義して(`[agents.claude-big] command = "claude"`・`model = "…"`。リポジトリ側は `agent = "claude-big"`)、それを指定します。tapi は、`[tapi] agent` のエージェントに従います。`pekoe --json ls` には、各セッションが最後に応答したモデル(`last_model`。会話記録の最後の assistant のメッセージから取ります)と、上書きした値(`model` / `effort`)が表示されます。

## issue 監視モード

`repos/<repo-id>.toml` に `[watch] enable = true` を書いたリポジトリでは、pekoed が `every` ごとに GitHub の open issue を見て、`labels` のどれかが付いた issue から、`pekoe new --from gh#N` と同じセッション(issue の題と本文を信頼できないデータとして区切ったプロンプト)を自動で作り、作業を始めさせます。見るのは pekoed 自身で、エージェントは使わないので、見ているだけではトークンを使いません。既定はオフで、書いたリポジトリだけを見ます。pekoed がそのリポジトリの場所を知っている(そこで TUI を開いた・セッションを作ったことがある。`w` に出る)必要があります。

- **発火の条件**: ラベルが付いていて、そのラベルを付けた人がリポジトリに write か admin の権限を持つこと(issue の events と collaborators の permission で確かめます)。確かめられないとき(bot が付けた・GitHub が答えない)は作りません
- **重複しない**: その issue のセッション(`--from gh#N` で作ったもの・ブランチ名が番号を含むもの。landed も)があれば作りません。一度作った(見送った)ラベルからは、セッションを `pekoe rm` した後も作り直しません。もう一度やらせたいときは、ラベルを外して付け直してください
- **失敗したとき**: 権限の問い合わせやセッションの作成(ポート・worktree・エージェントの設定など)が失敗したら、次のポーリングでもう一度試し、同じラベルで 3 回失敗したら打ち切ります(pekoed のログに理由が出ます)。直してからラベルを外して付け直すと、もう一度試します
- **上限**: 1 回に `max_per_poll` 本まで(失敗した分も数えます)、監視モードが作ったセッションが `max_running` 本作業中(か queued)の間は作りません。`[orchestrator] max_running` があれば、その待ち行列にも乗ります
- **見分け方**: 作ったセッションの `parent` は `pekoed` です(`pekoe --json ls`。ダッシュボードでは「from issue watch」)。tapi の `pekoe wait --mine` には入りません。監視オンのリポジトリは、TUI の [1] の見出しと `w` に `watch` の印が出ます
- **制限**: GitHub の events にラベルの記録がまだ出ていないうちに見ると、その issue に次の動きがあるまで発火しません(付け直せば見直します)。ラベルごとに新しい順に 100 件より古い issue は見えません。見た issue の記録(state DB の `watch:*`)は消えません
- pekoed は GitHub に書き込みません(コメント・ラベル・assign はしません)。`gh` がログインしていないと何もしません(pekoed のログに理由が出ます)

`pekoe config check` は `config.toml` と一緒に `repos/*.toml` も確かめます(知らないキー、`[watch]` の値、`[merge] method`、`[hooks] test` が空のままの `[review] required = false`)。設計は [orchestration.md の「issue 監視モード」](orchestration.md#issue-監視モード) にあります。

## スタイル(style.md)

エージェントに守らせたい、人やリポジトリごとに違ってよい決まり(PR 本文の書き方、CI を足すか、計測のしかた)は、設定ディレクトリの Markdown に書きます。同梱のスキルは pekoed の起動のたびに上書きされるので、そこを書き換えても残りません。スタイルのファイルはあなたのもので、pekoe は書き換えません。

- `~/.config/pekoe/style.md`: すべてのリポジトリ
- `~/.config/pekoe/repos/<repo-id>.md`: そのリポジトリだけ(`repos/<repo-id>.toml` の隣)

書き方は、枠ごとに見出し `## <枠の名前>` を置き、その下に本文を書きます。枠の一覧は pekoe が持っていて、今あるのは次の 4 つです。既定の文は中立にしてあります(`pr-body` は「リポジトリやユーザーの PR の決まりに従い、無ければ Summary / Changes / Test Plan」、`ci` は「依頼の完了条件とリポジトリの決まりに従う」、ほかは空)。本文の言語や「CI を足さない」のような自分の決まりは、ここに書きます。同梱のスキルと tapi は最初に `pekoe style` を読み、枠の文をスキルの既定より優先します(ただし依頼の完了条件・やらないことがいちばん優先で、人間だけの操作・マージ・独立レビューといった安全の線は緩めません)。

| 枠 | 中身 |
| --- | --- |
| `pr-body` | PR のタイトルと本文の書き方 |
| `ci` | CI を足す・変えるか、どう足すか |
| `measure` | 性能の計り方と報告のしかた |
| `notes` | そのほかエージェントに守らせたいこと(自由記述) |

```markdown
## pr-body
タイトルは英語、本文は日本語。## Summary と ## Test Plan を必ず書く。

## ci
CI のワークフローは足さない。確かめるのは手元の make test。
```

- **重ね方**: 既定 ← `style.md` ← `repos/<repo-id>.md`。同じ枠が両方にあれば、リポジトリの文が丸ごと勝ちます(足し合わせません)。見出しだけで本文が空の枠も「空にする」として効きます
- **読み方**: `pekoe style` が、重ねた結果を枠ごとに出どころ(`default` / `style.md` / `repos/<repo-id>.md`)と一緒に出します(`--json`、`pekoe style <枠>` で 1 つだけ、`--repo R` で別のリポジトリ)。どのリポジトリの分かは、呼び出したセッション(作業セッションならそのリポジトリ)で決まり、tapi chat では `style.md` と既定だけです。セッションの外(人の端末)では今いるディレクトリのリポジトリです
- **見出し**: `## ` で始まる行だけが枠の見出しです(`#` や `###` は本文。枠の名前は大文字小文字を区別しません。閉じの `##` は書いてもかまいません)。コードブロック(```` ``` ```` / `~~~`)の中の `##` は本文です。知らない枠・同じ枠の 2 回目(最初のものを使います)・最初の見出しより前の文は使わず、`pekoe style` は stderr(`--json` では `warnings`)に、`pekoe config check` は問題として出します
- **大きさ**: 1 ファイル 64 KiB まで、UTF-8。超えたもの・UTF-8 でないもの・読めないものは、そのファイルごと使いません(警告が出て、ほかの層はそのまま効きます)。ファイルが無い・空なら、その層が無いのと同じです
- **読むのは pekoed**: エージェントの sandbox は設定ディレクトリを読めない・書けないので([エージェントに pekoe を使わせるときの権限](agent-permissions.md))、`pekoe style` は pekoed に読ませます(API の `style.get`。トークンなしで呼べ、作業セッションと tapi chat から使えます)。スタイルを書き込む API はありません。リポジトリの中のファイルからは読みません(エージェントが自分の決まりを書き換えられないように。`[review] required` を `repos/<repo-id>.toml` に置くのと同じ考え方です)
- **強制は緩めない**: スタイルの文はエージェントへの指示として渡すだけです。pekoed の判定(マージしてよいかの根拠、独立レビューが要るか、land のテストなど)には使いません。「レビューは要らない」と書いても、`[review] required` が変わることはありません

`pekoe config check` は `style.md` と `repos/*.md` も確かめます(知らない枠・同じ枠の重複・枠の外の文・大きすぎる/UTF-8 でないファイル)。
