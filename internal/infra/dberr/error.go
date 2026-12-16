package dberr

import (
	"errors"
	"fmt"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	"github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
)

func WrapDBError(err error, msg string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return kerrors.NotFound("DB_NOT_FOUND", msg).WithCause(err)
	}
	return kerrors.InternalServer("DB_ERROR", msg).WithCause(err)
}

func WrapDBErrorf(err error, format string, args ...any) error {
	if err == nil {
		return nil
	}
	msg := fmt.Sprintf(format, args...)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return kerrors.NotFound("DB_NOT_FOUND", msg).WithCause(err)
	}
	return kerrors.InternalServer("DB_ERROR", msg).WithCause(err)
}

func IsDuplicateKey(err error) bool {
	if err == nil {
		return false
	}
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) && mysqlErr.Number == 1062 {
		return true
	}
	return false
}
