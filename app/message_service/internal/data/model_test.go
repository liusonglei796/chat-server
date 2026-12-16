package data

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/schema"
)

func TestSessionSeqModel_Schema(t *testing.T) {
	s, err := schema.Parse(&SessionSeqPO{}, &sync.Map{}, schema.NamingStrategy{})
	require.NoError(t, err)

	assert.Equal(t, "session_seq", s.Table)
	require.Len(t, s.PrimaryFields, 1)
	assert.Equal(t, "session_id", s.PrimaryFields[0].DBName)

	sessionIDField := s.LookUpField("SessionId")
	require.NotNil(t, sessionIDField)
	assert.Equal(t, "session_id", sessionIDField.DBName)
	assert.True(t, sessionIDField.PrimaryKey)

	lastSeqField := s.LookUpField("LastSeq")
	require.NotNil(t, lastSeqField)
	assert.Equal(t, "last_seq", lastSeqField.DBName)

	updatedAtField := s.LookUpField("UpdatedAt")
	require.NotNil(t, updatedAtField)
	assert.Equal(t, "updated_at", updatedAtField.DBName)
}
