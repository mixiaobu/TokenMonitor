// querycount.go — SQLite 语句计数钩子：E2E 基准记录「SQLite 查询数」（v1.0.2）。
//
// 设计裁决（v1.0.2 质量审查）：保留常驻原子计数，不引入观察器式
// （注册/nil 检查）。计数成本 = 每语句一次原子 Add（ns 级）；生产语句速率
// 由采集轮询与 API 读取驱动（每秒数十到数百条），总开销不足 SQLite 自身
// 每语句成本（µs–ms 级）的 0.01%，不可测量。观察器式省下的正是这次 Add
// （换成 nil 检查），净效果是为不可测量的收益增加一条注册路径与一个分支。
// 计数亦非纯测试用途：QueryCount/ResetQueryCount 是 DB 的公开诊断面（E2E
// 基准使用，运维排查同样可用）。按库隔离、无全局状态；语义由
// querycount_test.go 钉住。
//
// 实现：包装 modernc.org/sqlite 的 driver.Conn/driver.Stmt，在每条语句实际
// 执行时递增原子计数。经 sql.OpenDB + countingConnector 接入：不改动任何
// 现有 d.db.Query/Exec 调用点，也不注册全局驱动名（每库独立计数器）。
//
// 计数口径（与 database/sql 的执行路径一一对应，不漏不重）：
//   - 非事务查询/执行：优先走连接的 QueryContext/ExecContext（driver.
//     QueryerContext/ExecerContext 快路径），在快路径内计数；底层不支持时
//     返回 driver.ErrSkip，database/sql 回退 Prepare+Stmt 路径，由 Stmt 计数。
//   - prepared 语句（含事务内语句——事务语句经 tx.Prepare→conn.Prepare）：
//     在 Stmt.Query/Stmt.Exec 计数；Prepare 本身不计数（避免重复）。
//   - BEGIN/COMMIT/ROLLBACK 由驱动内部下发，不计为语句。
//
// PRAGMA/建表等 Open 阶段语句也计入；需要净增计数时在测量前 ResetQueryCount。
package storage

import (
	"context"
	"database/sql/driver"
	"sync/atomic"

	sqlitedrv "modernc.org/sqlite"
)

// countingConnector 持有目标库的原子计数器，为每个新连接注入计数包装。
// 经 sql.OpenDB 使用（不注册全局驱动名：计数器按库隔离，无共享状态）。
type countingConnector struct {
	dsn     string
	counter *atomic.Int64
}

func (c *countingConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := (&sqlitedrv.Driver{}).Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &countingConn{Conn: conn, counter: c.counter}, nil
}

// Driver 返回包装驱动标识；Open 仅为接口完整性（连接一律经 Connect 创建）。
func (c *countingConnector) Driver() driver.Driver { return countingDriver{} }

type countingDriver struct{}

func (countingDriver) Open(name string) (driver.Conn, error) {
	return (&sqlitedrv.Driver{}).Open(name)
}

// countingConn 在连接级语句执行时计数。
type countingConn struct {
	driver.Conn
	counter *atomic.Int64
}

// QueryContext 实现 driver.QueryerContext 快路径：底层支持则在此计数并委托；
// 不支持则返回 driver.ErrSkip，让 database/sql 回退 Prepare+Stmt 路径（由
// countingStmt 计数）——计数恰好一次。
func (c *countingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if qe, ok := c.Conn.(driver.QueryerContext); ok {
		c.counter.Add(1)
		return qe.QueryContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

// ExecContext 实现 driver.ExecerContext 快路径（语义同 QueryContext）。
func (c *countingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if xe, ok := c.Conn.(driver.ExecerContext); ok {
		c.counter.Add(1)
		return xe.ExecContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

// Prepare 不计数：prepared 语句的实际执行在 Stmt.Query/Stmt.Exec 处计数，
// 此处再计会重复。事务内语句同样经此路径（tx.Prepare→conn.Prepare）。
func (c *countingConn) Prepare(query string) (driver.Stmt, error) {
	stmt, err := c.Conn.Prepare(query)
	if err != nil {
		return nil, err
	}
	return &countingStmt{Stmt: stmt, counter: c.counter}, nil
}

// BeginTx 实现 driver.ConnBeginTx：直接透传底层事务（不包装——事务内语句经
// conn.Prepare→countingStmt 计数，无需在此另设计数）。
func (c *countingConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if bt, ok := c.Conn.(driver.ConnBeginTx); ok {
		return bt.BeginTx(ctx, opts)
	}
	//lint:ignore SA1019 底层不实现 ConnBeginTx 时 Begin 是唯一回退（modernc 走上方分支）
	return c.Conn.Begin()
}

// countingStmt 在 prepared 语句执行时计数。
type countingStmt struct {
	driver.Stmt
	counter *atomic.Int64
}

func (s *countingStmt) Query(args []driver.Value) (driver.Rows, error) {
	s.counter.Add(1)
	//lint:ignore SA1019 传统路径：底层 Stmt 不实现 StmtQueryContext 时 database/sql 才走这里
	return s.Stmt.Query(args)
}

func (s *countingStmt) Exec(args []driver.Value) (driver.Result, error) {
	s.counter.Add(1)
	//lint:ignore SA1019 传统路径：底层 Stmt 不实现 StmtExecContext 时 database/sql 才走这里
	return s.Stmt.Exec(args)
}
