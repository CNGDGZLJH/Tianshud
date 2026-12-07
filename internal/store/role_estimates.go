package store

import (
	"encoding/json"
	"fmt"

	"tianshu/internal/sched"
)

// LoadRoleEstimates 恢复已提交的角色采样。
func (s *Store) LoadRoleEstimates() (map[string]sched.RoleEstimate, error) {
	rows, err := s.db.Query(`SELECT role, seconds, memory_bytes FROM role_estimates`)
	if err != nil {
		return nil, fmt.Errorf("读取角色估计: %w", err)
	}
	defer func() { _ = rows.Close() }()
	estimates := make(map[string]sched.RoleEstimate)
	for rows.Next() {
		var role string
		var estimate sched.RoleEstimate
		if err := rows.Scan(&role, &estimate.Seconds, &estimate.MemoryBytes); err != nil {
			return nil, fmt.Errorf("解析角色估计: %w", err)
		}
		estimates[role] = estimate
	}
	return estimates, rows.Err()
}

// PutTaskCompletion 在同一事务中保存终态和角色估计。
func (s *Store) PutTaskCompletion(task *sched.Task, estimate sched.RoleEstimate) error {
	data, err := json.Marshal(task)
	if err != nil {
		return fmt.Errorf("编码任务终态: %w", err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("开始任务完成事务: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`INSERT INTO tasks(id,json) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET json=excluded.json`, task.ID, string(data)); err != nil {
		return fmt.Errorf("写入任务终态: %w", err)
	}
	if _, err := tx.Exec(`INSERT INTO role_estimates(role,seconds,memory_bytes) VALUES(?,?,?) ON CONFLICT(role) DO UPDATE SET seconds=excluded.seconds,memory_bytes=excluded.memory_bytes`, task.Role, estimate.Seconds, estimate.MemoryBytes); err != nil {
		return fmt.Errorf("写入角色估计: %w", err)
	}
	return tx.Commit()
}
