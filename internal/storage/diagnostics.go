// diagnostics.go — 请求级存储诊断（v1.0.6 契约 §1）：storage 操作的分段计时
// connWait / stmtExec / rowsScan。
//
// 设计约束：
//   - 低开销：默认关闭（诊断钩子为 nil 时热路径只多一次原子指针 Load）；
//   - 无隐私：只报告操作名、分段耗时与行数——不含 API Key/SQL 正文/参数值；
//   - 精确 connWait：经读池 Conn(ctx) 显式获取连接计时（database/sql 不暴露
//     单请求池等待；DB.Stats().WaitDuration 仍是池全局累计，语义不变，不得
//     读作单请求等待——slowlog 的 <phase>_poolwait 同口径）。
//
// slowlog 阶段命名（与 internal/api 协调，B 消费）：每个被 instrumented 的
// 存储操作 op 产生至多三条阶段记录：
//
//	<op>_connwait — 读池连接获取等待（单请求精确值）
//	<op>_exec     — 语句执行（Query/Exec 返回，不含行扫描）
//	<op>_scan     — 行迭代 + Scan
//
// 未 instrumented 的操作不产生分段记录（不伪造 0 值）；总耗时仍由 slowlog 的
// db.<name> 条目覆盖。

package storage

import (
	"context"
	"database/sql"
	"time"
)

// StorageOpTiming 是一次存储操作的分段计时。Rows 为扫描行数（查询类操作）；
// ConnWait 仅在显式从读池取连接的路径上有值。
type StorageOpTiming struct {
	Op       string
	ConnWait time.Duration
	StmtExec time.Duration
	RowsScan time.Duration
	Rows     int64
}

// DiagnosticsFunc 接收每次操作的分段计时。实现方（slowlog）负责线程安全。
type DiagnosticsFunc func(StorageOpTiming)

// SetDiagnostics 注册（或注销，f=nil）操作级诊断钩子。默认关闭。
func (d *DB) SetDiagnostics(f DiagnosticsFunc) {
	if f == nil {
		d.diag.Store(nil)
		return
	}
	d.diag.Store(&f)
}

// reportDiag 在钩子启用时上报一条分段计时（nil 检查后调用，热路径开销一次
// 原子 Load + 一次分支）。
func (d *DB) reportDiag(t StorageOpTiming) {
	if f := d.diag.Load(); f != nil {
		(*f)(t)
	}
}

// readConnAcquire 从读池获取一条连接并返回获取等待时长。连接获取是单请求
// 池等待的精确度量（v1.0.6-perf-todo §7）：调用方负责 conn.Close() 归还。
func (d *DB) readConnAcquire(ctx context.Context) (*sql.Conn, time.Duration, error) {
	t0 := time.Now()
	conn, err := d.rd.Conn(ctx)
	return conn, time.Since(t0), err
}

// scanRows 迭代 rows 并逐行调用 scan，累计 RowsScan 与行数。返回首个 Scan
// 错误；rows.Err() 在迭代结束后统一检查。
func scanRows(rows *sql.Rows, rowsScan *time.Duration, count *int64, scan func() error) error {
	t0 := time.Now()
	defer func() { *rowsScan = time.Since(t0) }()
	for rows.Next() {
		if err := scan(); err != nil {
			return err
		}
		*count++
	}
	return rows.Err()
}
