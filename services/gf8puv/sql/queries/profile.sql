-- name: GetProfileByCardId :one
SELECT *
FROM gf8dm7puv_card_profile
WHERE cardid = ?
AND game_type = ?;

-- name: UpdateCardProfile :exec
INSERT INTO gf8dm7puv_card_profile (game_type, cardid, name, color, recovery, styles, hidden, created_at, updated_at)
VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, CAST(strftime('%s', 'now') AS INTEGER), CAST(strftime('%s', 'now') AS INTEGER))
ON CONFLICT (game_type, cardid) DO
UPDATE SET color=?4, recovery=?5, styles=?6, hidden=?7, updated_at=CAST(strftime('%s', 'now') AS INTEGER);

-- name: UpdatePuzzleProgress :exec
INSERT INTO gf8dm7puv_puzzles (game_type, cardid, number, flags, out)
VALUES (?1, ?2, ?3, ?4, ?5)
ON CONFLICT (game_type, cardid, number) DO
UPDATE SET number=?3, flags=?4, out=?5;
