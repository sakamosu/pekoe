# 隔離した環境で動作確認するとき

本物のデーモンを汚さずに pekoe の動きを確かめたいときは、`PEKOE_HOME` / `PEKOE_SOCK` / `PEKOE_TMUX_SOCKET` / `PEKOE_WORKTREES` を一時的な値にして、別のデーモンを立てる。

- pekoe リポジトリなら `scripts/sandbox.sh` を使う(抜けると tmux サーバーごと片付く)
- 手で立てたときは、最後に同じ環境変数のまま `pekoe daemon stop --kill-agents --yes` で片付ける。`pekoe daemon stop` だけでは tmux サーバーが残る
- 片付けた後、`ps ax | grep 'tmux -L <ソケット名>'` で残っていないことを確かめる
- 新しいセッションに隔離環境での確認を任せるときも、プロンプトにこの片付けを書く
