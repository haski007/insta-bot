Frozen copy of the deploy-path files (taken at commit c1535b0) that
`TestCheckCatchesBreakage` and `TestAcceptedEdits` break and edit on purpose.
The live files are checked by `TestDeployConsistency`; editing them never
requires touching this directory.
