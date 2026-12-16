package app

import (
	"cmp"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

const guessScoreSQL = `INSERT INTO guess_scores(chat_id,user_id,name,points,best_ms) VALUES(?,?,?,?,?)
	ON CONFLICT(chat_id,user_id) DO UPDATE SET name=excluded.name,
	points=points+excluded.points, best_ms=min(best_ms,excluded.best_ms)`

type guessScore struct {
	Name   string `json:"name"`
	Points int    `json:"points"`
	BestMS int64  `json:"best_ms"`
}

type guessScores map[int64]guessScore

type guessStanding struct {
	rank, players, points int
	bestMS                int64
}

func (scores guessScores) award(win guessResult) {
	score := scores[win.userID]
	score.Name = win.name
	score.Points++
	if score.BestMS == 0 || win.ms < score.BestMS {
		score.BestMS = win.ms
	}
	scores[win.userID] = score
}

func (scores guessScores) compare(first, second int64) int {
	left, right := scores[first], scores[second]
	return cmp.Or(cmp.Compare(right.Points, left.Points), cmp.Compare(left.BestMS, right.BestMS), cmp.Compare(first, second))
}

func (scores guessScores) ranking(lang string, limit int) string {
	if len(scores) == 0 {
		return guessText(lang, "还没有人得分", "No points yet")
	}
	players := slices.SortedFunc(maps.Keys(scores), scores.compare)
	lines := make([]string, 0, limit)
	for index, player := range players[:min(limit, len(players))] {
		score := scores[player]
		lines = append(lines, fmt.Sprintf(guessText(lang, "%d. %s　%d 分 · %.1f 秒", "%d. %s   %d pts · %.1fs"),
			index+1, score.Name, score.Points, float64(score.BestMS)/1000))
	}
	return strings.Join(lines, "\n")
}

func (bot *TelegramBot) guessPlayerStanding(chatID, userID int64) (guessStanding, error) {
	if bot.store != nil {
		var standing guessStanding
		err := bot.store.db.QueryRow(`WITH ranked AS (
			SELECT user_id,points,best_ms,
				row_number() OVER (ORDER BY points DESC,best_ms,user_id) AS place,
				count(*) OVER () AS players
			FROM guess_scores WHERE chat_id=?
		) SELECT place,players,points,best_ms FROM ranked WHERE user_id=?`, chatID, userID).
			Scan(&standing.rank, &standing.players, &standing.points, &standing.bestMS)
		if errors.Is(err, sql.ErrNoRows) {
			return guessStanding{}, nil
		}
		return standing, err
	}
	bot.guess.mu.Lock()
	defer bot.guess.mu.Unlock()
	scores := bot.guess.scores[chatID]
	score, ok := scores[userID]
	if !ok {
		return guessStanding{}, nil
	}
	standing := guessStanding{rank: 1, players: len(scores), points: score.Points, bestMS: score.BestMS}
	for other := range scores {
		if scores.compare(other, userID) < 0 {
			standing.rank++
		}
	}
	return standing, nil
}

func (manager *guessManager) snapshotScores() map[int64]guessScores {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if len(manager.scores) == 0 {
		return nil
	}
	snapshot := make(map[int64]guessScores, len(manager.scores))
	for chatID, scores := range manager.scores {
		snapshot[chatID] = maps.Clone(scores)
	}
	return snapshot
}

func (bot *TelegramBot) saveGuessPoint(chatID int64, win guessResult) error {
	if bot.store != nil {
		_, err := bot.store.db.Exec(guessScoreSQL, chatID, win.userID, win.name, 1, win.ms)
		return err
	}
	manager := &bot.guess
	manager.mu.Lock()
	if manager.scores == nil {
		manager.scores = make(map[int64]guessScores)
	}
	if manager.scores[chatID] == nil {
		manager.scores[chatID] = make(guessScores)
	}
	manager.scores[chatID].award(win)
	manager.mu.Unlock()
	bot.requestStateSave()
	return nil
}

func (bot *TelegramBot) guessLeaders(chatID int64) (guessScores, error) {
	if bot.store == nil {
		bot.guess.mu.Lock()
		defer bot.guess.mu.Unlock()
		return maps.Clone(bot.guess.scores[chatID]), nil
	}
	rows, err := bot.store.db.Query(`SELECT user_id,name,points,best_ms FROM guess_scores
		WHERE chat_id=? ORDER BY points DESC,best_ms,user_id LIMIT 10`, chatID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	scores := make(guessScores)
	for rows.Next() {
		var userID int64
		var score guessScore
		if err := rows.Scan(&userID, &score.Name, &score.Points, &score.BestMS); err != nil {
			return nil, err
		}
		scores[userID] = score
	}
	return scores, rows.Err()
}
