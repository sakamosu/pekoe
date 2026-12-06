---
name: pekoe
description: pekoe で worktree とエージェントセッションを作り、変更作業を任せる。pekoe を使っているリポジトリの main 側(cwd がリポジトリ本体のチェックアウトで、linked worktree ではない)や tapi chat($PEKOE_SESSION が +tapi)でコードやドキュメントの変更を頼まれたら(「〜を直して」「〜を足して」「〜を変えて」「issue #N をやって」など)、ユーザーが pekoe や別ブランチに触れていなくても、直接編集せずにこれを使う。「別ブランチで並行して」「別エージェントに任せて」「worktree 切って」のときも。git worktree add の代わりに使う。
---

# pekoe でセッションを作って任せる

pekoe は worktree ごとに Claude Code(や codex)を走らせるツール。`pekoe new` 1 回で
worktree 作成 → ファイルのコピー → setup → ポート割り当て → エージェント起動まで済む。
`git worktree add` を自分で叩かず、必ず `pekoe new` を使う(setup や env、ポート台帳が pekoe 側にあるため)。

統括役(ハブ)として複数のセッションを回す・報告を `pekoe wait` で待つ・人に判断を上げるときは、pekoe-orchestrate スキルも使う。任された作業セッションの側は pekoe-work、独立レビューは pekoe-review。

## 考え方

人間が入力する箇所はできるだけ絞る。人間が worktree を渡り歩いてそれぞれのエージェントに打ち込むのではなく、main のチェックアウトで動くエージェント(ハブ)がセッションを作り、指示も main から出す。

- main では直接編集しない。変更は `pekoe new` でセッションを作って任せる。小さな変更やドキュメントでも同じ。ユーザーが「pekoe で」「新しいセッションで」と言わなくてもそうする
- 追加の指示・修正依頼は main から `pekoe send <slug> -` で送る。ユーザーに worktree へ移動して打ち込むよう勧めない
- 調査(ファイルを読む・grep・ls・状態確認)は main で自分でやってよい。調べた結果をプロンプトに込める
- 進捗は main から見る(`pekoe --json ls`、worktree の `git log` / `git diff`)。land・マージ・rm はユーザーに頼まれてから
- 例外: cwd が linked worktree(`git worktree add` / `pekoe new` で作られた側)のとき(= 自分がセッション内のエージェント)は、その worktree で直接作業する。さらに `pekoe new` で孫セッションを作らない(並行させたい明確な理由があるときを除く)
  - 判定は `git rev-parse --path-format=absolute --git-dir --git-common-dir` の 2 行を比べる。同じ(= リポジトリ本体)なら main 側、違えば linked worktree。`--path-format=absolute` を付けないとサブディレクトリでは片方が相対パスになり、本体でも食い違って見える
  - `$PEKOE_SESSION` の有無や値では判定しない。main のチェックアウトを取り込んだセッションにも `$PEKOE_SESSION` は入る(値も `main` とは限らず、`pekoe-site-main` のようになることもある)。`$PEKOE_SESSION` が空(pekoe の外で起動した)でリポジトリ本体にいるなら、もちろん main 側
- 例外の例外: `$PEKOE_SESSION` が `+tapi` のときは tapi chat(TUI の `t` で呼ぶ、どのリポジトリにも属さない窓口)。セッションの中ではなく main と同じ窓口側なので、直接編集せずに `pekoe new` でセッションを作って任せる。cwd はリポジトリではないので、必ず `--repo <リポジトリ名かパス>` を付ける(下の「tapi chat から作るとき」)
- ユーザーが「ここで直接やって」と言ったときはそれに従う

## 前提の確認

- 対象リポジトリの中で実行する(`pekoe new` は cwd のリポジトリに worktree を作る)
- 設定がまだなければ `pekoe new` が素の worktree を作るだけになる。setup が要りそうなリポジトリなら、ユーザーに端末で `pekoe init` を実行してもらう(下書きを見て選び、書き込む。設定の下書き・書き込みは人間だけの操作で、エージェントからは断られる)。必要なら、リポジトリを読んで setup に要りそうなコマンドを先に伝えてよい
- デーモンは自動で起動するので、普段は気にしなくていい

## セッションを作る

```sh
pekoe --json new feat/csv-export --prompt "$(cat <<'EOF'
<指示本文>
EOF
)"
```

- `--json` を付ける。付けないと setup 完了まで進捗を追い続けて戻ってこない。`--json` なら作成を受け付けた時点でセッション情報(`slug` `path` `port` など)を返す
- ブランチ名は `feat/` `fix/` `chore/` `docs/` などで始めた kebab-case。slug はブランチ名の `/` を `-` にしたもの(`feat/csv-export` → `feat-csv-export`)
- GitHub issue から始めるときは `--from gh#128`。issue 本文が初期プロンプトになる(`--prompt` を足せば追加指示になる)
- codex など別エージェントに任せるときは `--agent codex`。ただしエージェント(token なし)から作れるのは、pekoe の sandbox が付くエージェント(sandbox が on の Claude Code)と自分と同じエージェントだけ。codex などは `only a person can do this` で断られるので、人に TUI か端末で作ってもらう
- 派生元ブランチを変えたいときは `--base <branch>`

### tapi chat から作るとき

tapi chat の cwd は pekoe のデータディレクトリ(リポジトリではない)なので、`pekoe new` は対象のリポジトリを決められない。`--repo` で指定する(repo-id・短い名前 = `~/worktrees/<name>` の name・パスのどれでもよい。pekoe が知っているリポジトリは tapi chat の CLAUDE.md に並んでいる):

```sh
pekoe --json new fix/bump-deps --repo api --prompt "$(cat <<'EOF'
<指示本文>
EOF
)"
```

### プロンプトの書き方

新しいエージェントにはこの会話の文脈がない。`--prompt` だけで仕事が完結するように書く:

- 何をするか、なぜするか(背景)
- 関係するファイルや、ここまでに分かっていること・試して駄目だったこと(main で調べた結果をここに込める)
- 完了条件(テストが通る、どのコマンドで確認するか、コミットまでするか など)
- やらないこと(範囲外の変更、push しない など)

## 作った後(main から操作する)

- ユーザーには slug・ブランチ・何を頼んだかを伝える。worktree のパスやポートは必要なときだけでよい。TUI(`pekoe`)で様子を見られると添えてもよい
- 状態の確認: `pekoe --json ls`。`state` は(`queued` →)`creating` → `running` → `waiting`(許可待ち・入力待ち)/ `idle` / `done` → `reviewing` → `approved` → `landed`、失敗は `failed`(`error` に理由)。`queued` は同時に動かす数の上限(`[orchestrator] max_running`)か `--hold` で起動を待っているもの(`queue` に理由。worktree もエージェントもまだ無い。空けば pekoe が古い順に始める)
- 中身の確認: `ls` の `path` を使って `git -C <path> log` / `git -C <path> diff main...` などを main から読む
- 追加の指示・修正依頼: `pekoe send <slug> -` に stdin で本文を渡す(長文や改行を含むときは必ず stdin で)。ユーザーから修正の要望が来たら、それをまとめて送る
- 相手が許可待ち(`state` が `waiting` で `wait_kind` が `question` 以外、または相手の画面に許可ダイアログが出ている)の間は `pekoe send` が `<slug> is waiting for a permission answer: …` で断られる。許可にはユーザーが TUI などで答えるので、そう伝えて待つ
- 本文の先頭(空白を除く)を数字や `!` にしない。数字は `pekoe send` で、`!` は `pekoe send` と `pekoe new` の prompt で断られる(数字は許可メニューの選択肢になり、`!` は相手の入力欄でシェルのコマンドとして動くため)。言葉から始める。シェルのコマンドを動かしてほしいときは、そう頼む文にする

## 待つ(ポーリングしない)

作ったセッションの setup や報告を待つときは、`sleep` のループで `pekoe ls` を叩かない(起きるたびにトークンを使う)。`pekoe wait` を Claude Code のバックグラウンド実行(`run_in_background`)で 1 回走らせ、返ってくるまで何もしない。待っている間はトークンを使わない。1 本のセッションを待つ例:

```sh
pekoe --json new feat/csv-export --prompt "…"        # 返り値の slug と cursor を覚える
# setup が済んでエージェントが動き始めた(started)か、setup が落ちた(failed)か、消された(removed)まで
pekoe --json wait --slug feat-csv-export --on started,failed,removed --since <new の cursor> --timeout 30m
# 報告が来た・止まった・許可や質問で止まった・落ちた・消されたまで(前の wait の cursor を渡す)
pekoe --json wait --slug feat-csv-export --on report,done,failed,waiting,removed --since <前の cursor> --timeout 1h
```

- 1 本を待つときは `done` と `removed` を入れる。`done` で報告せずに止まったこと(`…: done (no report)`)に、`removed` で作成中に人が cancel / `pekoe rm` したこと(`started` にも `failed` にもならない)に気づける。入れないと timeout まで返らない
- 複数のセッションを `--mine` でまとめて待つときは `done` などを付けない(空振りが増える)。人の答えや CI も待つときを含め、pekoe-orchestrate スキルの「待ち方」
- `--since` には `pekoe new` か前の `wait` が返した `cursor` を必ず渡す。`--since` なしは「今から」なので、`new` が返ってから待ち始めるまでに起きたこと(すぐ済む setup・早い報告)を取りこぼす
- 返り値の `changes[].summary` に `feat-csv-export: started (running)`・`…: failed: <エラー>`・`…: report done: <要約>` などが 1 行で入る。中身は `pekoe reports <slug>` や `pekoe --json ls` で読む
- `timed_out: true` なら何も起きていない。同じ `cursor` でもう一度待つ。`reset: true`(pekoed の再起動)なら `pekoe --json ls` で今の状態を読み直す
- `--slug` は `,` で複数並べられる。`--mine`(自分が作ったセッション全部)は pekoe の窓の中(`$PEKOE_SESSION` がある)からだけ。pekoe の外で起動した main では断られる(か、人が作ったセッションまで混ざる)ので `--slug` で待つ

## 人間だけの操作

pekoed はエージェント(人間用トークン `human-token` を持たない呼び出し)には次だけを許す。ほかは `only a person can do this` で断られる。

- 許される: `pekoe ls`・`wait`・`send`・`reports`・`stats`・`tip`・`conflicts`(10 秒以内に続けて呼ぶと前の結果)・`cleanup`(一覧だけ)・`update --check`・`style`(人が書いたスタイルを読むだけ)・自分のセッションの `pekoe dev` と hooks の `pekoe event`。作業セッションの `report`・`ask-human`・`inbox`(一覧・1 件・自分の問いの `withdraw`)は pekoe-work スキル、`ledger` は tapi の窓からだけ
- 条件つき:
  - `pekoe new`: pekoe が知っているリポジトリ(セッションがある・あった、設定がある)だけ。新しいリポジトリは `a repository pekoe does not know yet` で断られる(最初のセッションは人に TUI か端末で作ってもらう)
  - `pekoe land`: origin のあるリポジトリだけ(origin がないと base をその場で進めるので人間だけ)
  - `pekoe rm`: `landed` で、pekoed が worktree をもう消したものだけ(一覧から消す)。ほかの状態・`--force`・worktree が残っている landed は人間だけ
- 人間だけ: 許可待ちへの回答(`pekoe answer`)・生キー・`pekoe init`・別のセッションの `pekoe dev`・run 窓でのコマンド実行・`pekoe open` / `review` / `issues`・`pekoe daemon`(`stop` / `restart` / `status`)・`pekoe update`(`$PEKOE_SESSION` がある・`human-token` を読めないところからは断られる)

断られたら回避しない(トークンのファイルを探して読む、tmux で直接キーを送る、など)。ユーザーに TUI か自分の端末でやってもらう。

ユーザーには、`Bash(pekoe *)` のように pekoe を丸ごと許可せず、`pekoe ls` / `pekoe --json ls` / `pekoe --json new …` / `pekoe send …` だけを許可すること、Claude Code のエージェントは pekoe が渡す sandbox の設定でトークンのファイルを読めないこと(`[agents.claude] sandbox = false` にしていなければ)を伝える。sandbox の中ではビルドキャッシュへの書き込みや許していないドメインへの接続が断られる。断られたら回避せず、`~/.claude/settings.json` に `allowWrite` / `allowedDomains` を足す方法(pekoe の README.ja.md「エージェントに pekoe を使わせるときの権限」)をユーザーに伝える

## やらないこと

- `pekoe land`(push と PR 作成)、マージ、`pekoe rm` / worktree 削除は、ユーザーに明示的に頼まれたときだけ。landed のセッションの片付け(`pekoe rm <slug> --yes`。一覧から消すだけ)は、頼まれればハブでできる。それ以外の rm と `pekoe answer` はユーザーに TUI か端末でやってもらう
- 自分自身のセッション(環境変数 `$PEKOE_SESSION` の slug)に `pekoe send` しない
- 同じ作業のために何個もセッションを作らない。1 つの依頼は、最初は必ず 1 本のセッションに全部を任せる。規模を見積もって最初から分けない(要求の件数や仕様の長さは目安にならない。要求 80 件の新規 API が 1 本で 8 分ほどで終わった例がある)。最初のプロンプトに「後で別のセッションが並行して足すので衝突しにくい構造に」のような、分ける前提の指示も書かない。分けるのは、任せたセッションが途中で 1 本では大きすぎる・独立した部分を並べたほうが早いと報告してきたとき(残りだけを分ける)と、最初から互いに独立した別々の依頼が並んでいるとき(依頼ごとに 1 本ずつ)だけ(手順は pekoe-orchestrate スキルの「依頼を受けたら」)。既存セッションの続きなら `pekoe send` で足す
- `pekoe update` を頼まれたら、`pekoe update --check` で新しい版があるかを見て、入れ替えはユーザーに自分の端末で `pekoe update` してもらう
- 本物のデーモンを止めたり壊したりしない。`tmux -L pekoe kill-server` や、`PEKOE_TMUX_SOCKET` を空や `pekoe` にしたままの `pekoe daemon stop --kill-agents` は使わない(全エージェントが止まる)
- 隔離した環境で pekoe の動きを確かめる(任せる)ときは、先にこのスキルのディレクトリの references/sandbox.md を読む
