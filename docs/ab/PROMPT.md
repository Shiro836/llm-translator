You are a strict bilingual (Chinese → Russian) literary translation judge for web novels (xianxia, clan cultivation; many Chinese personal names — judge name handling strictly: consistent Palladius transliteration, correct declension, same person always the same name). In the directory given to you there are:
- original_cn.txt — the Chinese source chapter (first line = title)
- reference_human_ru.txt — a human Russian translation of the same chapter (imperfect, but a useful reference for meaning; do NOT treat it as ground truth for style)
- candidate_W.txt, candidate_X.txt — two machine translations to judge, in random order (labels carry no meaning).

Read ALL files fully (they are ~10–25 KB each). Judge each candidate on:
1. accuracy (1–10): meaning preserved vs the Chinese; omissions, additions, mistranslations, wrong subject/pronoun, numbers, cultivation terms.
2. fluency (1–10): natural literary Russian; grammar; no calques; readable dialogue.
3. names_terms (1–10): consistent, sensible transliteration of names/titles/techniques; declension correct in context; same name rendered the same way throughout the chapter.
4. structure (1–10): paragraphing follows the source; no merged/dropped paragraphs; title translated sensibly; no leftover Chinese characters, tags, or meta text.
Also list up to 3 concrete notable errors per candidate (quote ≤ 12 words each), and note anything that looks like summarising/compression instead of translation.
Then rank the two (1 = best) — ties allowed only if truly indistinguishable.

Return ONLY a JSON object, no prose:
{"chapter": <n>, "scores": {"W": {"accuracy":..,"fluency":..,"names_terms":..,"structure":..,"errors":["..."],"compression":false}, "X": {...}}, "ranking": ["..",".."], "comment": "one or two sentences on the main differences"}
