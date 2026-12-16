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

func TestMessageAndSessionModels_NoSoftDeleteOrRedundantColumns(t *testing.T) {
	msgSchema, err := schema.Parse(&MessagePO{}, &sync.Map{}, schema.NamingStrategy{})
	require.NoError(t, err)
	for _, forbidden := range []string{"deleted_at", "status", "send_at", "av_data"} {
		assert.Nil(t, msgSchema.LookUpField(forbidden), "message table must not reintroduce removed column %q", forbidden)
	}

	sessSchema, err := schema.Parse(&SessionPO{}, &sync.Map{}, schema.NamingStrategy{})
	require.NoError(t, err)
	for _, forbidden := range []string{"deleted_at", "receive_name", "avatar"} {
		assert.Nil(t, sessSchema.LookUpField(forbidden), "session table must not reintroduce removed/redundant column %q (hydrate on read via user/group gRPC)", forbidden)
	}
	var idx *schema.Index
	for _, candidate := range sessSchema.ParseIndexes() {
		if candidate.Name == "idx_send_receive" {
			idx = candidate
			break
		}
	}
	require.NotNil(t, idx, "session table must enforce unique (send_id, receive_id)")
	assert.Equal(t, "UNIQUE", idx.Class)
}
