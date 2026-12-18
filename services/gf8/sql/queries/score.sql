-- name: AddScore :exec
INSERT INTO gf8dm7_scores
(game_type, musicid, seq, score, created_at)
VALUES
(?,?,?,?,CAST(strftime('%s', 'now') AS INTEGER));

-- name: AddRankedScore :exec
INSERT INTO gf8dm7_ranked_scores
(game_type, musicid, seq, score, flags, name, created_at)
VALUES
(?,?,?,?,?,?,CAST(strftime('%s', 'now') AS INTEGER));

-- name: GetTotalRankedScoreCounts :many
SELECT musicid, COUNT(*) AS count
FROM gf8dm7_scores
WHERE musicid IN (sqlc.slice('musicids'))
AND game_type = ?
GROUP BY musicid;


-- name: GetScoreRank :one
SELECT COUNT(*) AS count
FROM gf8dm7_scores
WHERE musicid = ?
AND game_type = ?
AND seq = ?
AND score >= ?;