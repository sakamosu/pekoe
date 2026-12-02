# コマンドが無いと言われたら(古い pekoe)

`pekoe report` / `pekoe reports`・`pekoe wait`・`pekoe ask-human` / `pekoe inbox`・`pekoe ledger`・`pekoe new` の `--request` / `--after` / `--hold` は今の pekoe にある。古い pekoe でどれかが無ければ、使い方の一覧が出て終了コード 2 で終わる(`unknown flag` も同じ)。そのときは:

- 人に `pekoe update` を頼み、それまでは無いものを使わずに進める(順序はプロンプトと人への報告に書く)
- 回避のために別の手段(state.db を読む、ファイルに記録を作る)を探さない
