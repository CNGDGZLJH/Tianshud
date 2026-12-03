package store

import (
	"encoding/json"
	"fmt"
	"tianshu/internal/sched"
)

// PutTask 保存调度器的任务描述、状态和对应的 Agent。
func (s *Store) PutTask(t *sched.Task) error {
	data, err := json.Marshal(t)
	if err != nil {
		return fmt.Errorf("编码任务 %s: %w", t.ID, err)
	}
	_, err = s.db.Exec(`INSERT INTO tasks(id,json) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET json=excluded.json`, t.ID, string(data))
	return err
}

// LoadTasks 读取已保存的任务，供守护进程重建依赖表。
func (s *Store) LoadTasks() ([]*sched.Task, error) {
	rows, err := s.db.Query(`SELECT id,json FROM tasks ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var tasks []*sched.Task
	for rows.Next() {
		var id string
		var data []byte
		var t sched.Task
		if err := rows.Scan(&id, &data); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &t); err != nil {
			return nil, fmt.Errorf("解析任务 %s: %w", id, err)
		}
		if id != t.ID {
			return nil, fmt.Errorf("任务 %s 的 ID 不一致", id)
		}
		tasks = append(tasks, &t)
	}
	return tasks, rows.Err()
}
