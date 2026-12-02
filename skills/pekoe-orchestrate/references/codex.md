# codex などスキルを読めないエージェントに任せるとき

`--agent codex` などは pekoe の sandbox が付かないので、ハブが Claude Code なら作れない(`only a person can do this`)。人に作ってもらい、プロンプトは次のようにする。

プロンプトのテンプレートの「最後に」を pekoe-work の要点に置き換える: 実装 → テスト → 自分で差分を読み直す → コミット → `pekoe land <slug>` → `pekoe report "<要約>" --status done --evidence <PR の URL>`。何も実行せずに「直した」と言わない、詰まったら `pekoe report - --status blocked` に理由を書く。
