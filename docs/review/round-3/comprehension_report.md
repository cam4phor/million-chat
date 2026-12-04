# Round 3 · Stage 6 · Comprehension — 0 blockers, 6 major, 10 nits
Paraphrases of proposal and prototype: both possible.
1 MAJOR isolation promise (L116) vs app-wide code-4 throttle (L296, L265).
2 MAJOR DM fallback can't match sender.id to comment_user_id if ids differ and no tap; "works either way" too broad (L214, L218, L414).
3 MAJOR DM fallback vs run already Expired/Done/Failed; follow gate in fallback undefined (L218, L253).
4 MAJOR delivery_mode "per account" but test runs once; how does account #500 get it? (L94, L410)
5 MAJOR sweeper uncertain rule vs never-started jobs and reads (L207, L259, L304).
6 MAJOR follow-gate ask button, second tap vs position model, 3-action count (L97, L217, L286).
Nits: 7 single-dispatcher guarantee in hosted (leader election). 8 next_slot undefined; burst of 2; units. 9 7 d vs 6.5 d replay. 10 `position` two meanings. 11 goals list L24. 12 14-day rule vs unconditional unique key. 13 backlog per reel vs per account. 14 unpublish + Dispatched. 15 400 events/s derivation. 16 "standard access… app role" unexplained.
