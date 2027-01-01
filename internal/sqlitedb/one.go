package sqlitedb

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
)

// 한 파일에 짧은 일을 수백 번 하는 쪽이 일마다 파일을 새로 열지 않게 한다. 연결은 하나이고, 일마다 그 위에 *sql.DB를 새로 준다. 닫아도
// 연결은 남는다. 연결이 하나라서, 해 본 것을 통째로 무르는 일(Try)도 파일을 복사하지 않고 한다.

var (
	// ErrLent is another DB of a One in use before the one given last was closed.
	ErrLent = errors.New("the connection is in use by another DB")
	errOver = errors.New("the transaction of a try ended before the try did")
)

// fullConn is what a connection of the driver is beside driver.Conn. One that passes on only a part of it changes how
// database/sql treats it.
type fullConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
	driver.SessionResetter
	driver.Validator
}

// One is one connection to a file, used through many DBs one after another. It is not for use by several goroutines at once.
type One struct {
	path   string
	driver driver.Driver
	conn   fullConn
	mu     sync.Mutex
	lent   bool
	trying bool
}

// OpenOne opens path, which must be there, as OpenWith does with o.Existing, and keeps the connection until Close.
func OpenOne(path string, o Options) (*One, error) {
	o.Existing = true
	db, err := OpenWith(path, o) // 없는 파일과 상한 파일을 같은 오류로 알린다
	if err != nil {
		return nil, err
	}
	defer db.Close()
	conn, err := db.Driver().Open(dsnOf(path, o))
	if err != nil {
		return nil, err
	}
	full, ok := conn.(fullConn)
	if !ok {
		return nil, errors.Join(fmt.Errorf("%T lacks an interface of the driver", conn), conn.Close())
	}
	return &One{path: path, driver: db.Driver(), conn: full}, nil
}

// DB is a DB over the connection. The caller closes it, which leaves the connection open, before it uses another one: else the
// other fails with ErrLent.
func (o *One) DB() *sql.DB {
	db := sql.OpenDB(lender{o})
	db.SetMaxOpenConns(1)
	return db
}

// Try runs do and undoes all that was written through the DBs of o meanwhile, whatever do returns. Transactions of do are kept
// or rolled back among themselves as ever. After an error that is not do's own the file may hold a part of it, and is not to
// be used any more.
func (o *One) Try(do func() error) error {
	if err := o.free(); err != nil {
		return err
	}
	if err := o.exec("BEGIN IMMEDIATE"); err != nil {
		return err
	}
	o.trying = true
	err := do()
	o.trying = false
	if lerr := o.free(); lerr != nil {
		return errors.Join(err, lerr)
	}
	// 디스크가 차는 것 같은 오류는 SQLite가 바깥 트랜잭션까지 스스로 무른다. 그 뒤의 쓰기는 파일에 남았을 수 있다: 무를 것이 없다는
	// 오류로 알아본다.
	if rerr := o.exec("ROLLBACK"); rerr != nil {
		return errors.Join(err, errOver, rerr)
	}
	return err
}

// Close closes the connection.
func (o *One) Close() error { return o.conn.Close() }

// Making are the pragmas (Options.Pragmas) of a file that nobody else has open and that is thrown away after any trouble, until
// Settle: nothing waits for the disk, and what was undone is taken back from memory. In the WAL it would be read from the disk
// again after each Try.
var Making = []string{"synchronous(OFF)", "journal_mode(MEMORY)", "temp_store(MEMORY)", "cache_size(-65536)"}

// Settle closes a file opened with Making, in WAL mode, all of it in the file itself and on the disk.
func (o *One) Settle() error {
	err := o.free()
	if err == nil {
		err = o.intoWAL()
	}
	if err = errors.Join(err, o.Close()); err != nil {
		return err
	}
	f, err := os.OpenFile(o.path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

// 바꾸지 못해도 오류가 나지 않고 있던 방식을 답한다.
func (o *One) intoWAL() error {
	rows, err := o.conn.QueryContext(context.Background(), "PRAGMA journal_mode=WAL", nil)
	if err != nil {
		return err
	}
	defer rows.Close()
	row := make([]driver.Value, len(rows.Columns()))
	if err := rows.Next(row); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if fmt.Sprint(row[0]) != "wal" {
		return fmt.Errorf("the journal mode stays %v", row[0])
	}
	return nil
}

func (o *One) exec(query string) error {
	_, err := o.conn.ExecContext(context.Background(), query, nil)
	return err
}

func (o *One) free() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.lent {
		return ErrLent
	}
	return nil
}

// lender gives the connection to one DB at a time.
type lender struct{ o *One }

func (l lender) Driver() driver.Driver { return l.o.driver }

func (l lender) Connect(context.Context) (driver.Conn, error) {
	l.o.mu.Lock()
	defer l.o.mu.Unlock()
	if l.o.lent {
		return nil, ErrLent
	}
	l.o.lent = true
	return &lentConn{fullConn: l.o.conn, o: l.o}, nil
}

// lentConn is the connection as one DB has it.
type lentConn struct {
	fullConn
	o *One
}

func (c *lentConn) Close() error {
	c.o.mu.Lock()
	defer c.o.mu.Unlock()
	c.o.lent = false
	return nil
}

// Unwrap is for the driver (sqlite.NewConnector).
func (c *lentConn) Unwrap() driver.Conn { return c.fullConn }

func (c *lentConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if !c.o.trying {
		return c.fullConn.BeginTx(ctx, opts)
	}
	if err := c.o.exec("SAVEPOINT tried"); err != nil {
		return nil, err
	}
	return triedTx{c.o}, nil
}

// triedTx is a transaction inside Try.
type triedTx struct{ o *One }

func (t triedTx) Commit() error { return t.o.exec("RELEASE tried") }

func (t triedTx) Rollback() error {
	return errors.Join(t.o.exec("ROLLBACK TO tried"), t.o.exec("RELEASE tried"))
}
