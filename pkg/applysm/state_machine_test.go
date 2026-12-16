package applysm

import (
	"testing"

	"chat_server/pkg/enum/apply/apply_status"
)

func TestCheckTransition(t *testing.T) {
	tests := []struct {
		name         string
		curStatus    int8
		targetStatus int8
		want         TransitionDecision
	}{
		{"pending to agree", apply_status.PENDING, apply_status.AGREE, DecisionProceed},
		{"pending to refuse", apply_status.PENDING, apply_status.REFUSE, DecisionProceed},
		{"pending to blocked", apply_status.PENDING, apply_status.BLOCKED, DecisionProceed},
		{"agree to agree idempotent", apply_status.AGREE, apply_status.AGREE, DecisionIdempotentOK},
		{"refuse to refuse idempotent", apply_status.REFUSE, apply_status.REFUSE, DecisionIdempotentOK},
		{"blocked to blocked idempotent", apply_status.BLOCKED, apply_status.BLOCKED, DecisionIdempotentOK},
		{"agree to refuse rejected", apply_status.AGREE, apply_status.REFUSE, DecisionAlreadyProcessed},
		{"agree to blocked rejected", apply_status.AGREE, apply_status.BLOCKED, DecisionAlreadyProcessed},
		{"refuse to agree rejected", apply_status.REFUSE, apply_status.AGREE, DecisionAlreadyProcessed},
		{"refuse to blocked rejected", apply_status.REFUSE, apply_status.BLOCKED, DecisionAlreadyProcessed},
		{"blocked to agree rejected", apply_status.BLOCKED, apply_status.AGREE, DecisionAlreadyProcessed},
		{"blocked to refuse rejected", apply_status.BLOCKED, apply_status.REFUSE, DecisionAlreadyProcessed},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := CheckTransition(tc.curStatus, tc.targetStatus)
			if got != tc.want {
				t.Fatalf("CheckTransition(%d, %d) = %v, want %v", tc.curStatus, tc.targetStatus, got, tc.want)
			}
		})
	}
}

func TestResolveCASConflict(t *testing.T) {
	tests := []struct {
		name             string
		exists           bool
		actualTargetID   string
		expectedTargetID string
		actualStatus     int8
		targetStatus     int8
		wantKind         CASResolutionKind
		wantMsg          string
	}{
		{
			name:             "record missing",
			exists:           false,
			expectedTargetID: "T1",
			targetStatus:     apply_status.AGREE,
			wantKind:         ResolutionNotFound,
			wantMsg:          "申请记录不存在",
		},
		{
			name:             "target mismatch",
			exists:           true,
			actualTargetID:   "T2",
			expectedTargetID: "T1",
			actualStatus:     apply_status.PENDING,
			targetStatus:     apply_status.AGREE,
			wantKind:         ResolutionTargetMismatch,
			wantMsg:          "目标记录不匹配",
		},
		{
			name:             "concurrent agree idempotent",
			exists:           true,
			actualTargetID:   "T1",
			expectedTargetID: "T1",
			actualStatus:     apply_status.AGREE,
			targetStatus:     apply_status.AGREE,
			wantKind:         ResolutionIdempotentOK,
			wantMsg:          "",
		},
		{
			name:             "concurrent refuse idempotent",
			exists:           true,
			actualTargetID:   "T1",
			expectedTargetID: "T1",
			actualStatus:     apply_status.REFUSE,
			targetStatus:     apply_status.REFUSE,
			wantKind:         ResolutionIdempotentOK,
			wantMsg:          "",
		},
		{
			name:             "concurrent blocked idempotent",
			exists:           true,
			actualTargetID:   "T1",
			expectedTargetID: "T1",
			actualStatus:     apply_status.BLOCKED,
			targetStatus:     apply_status.BLOCKED,
			wantKind:         ResolutionIdempotentOK,
			wantMsg:          "",
		},
		{
			name:             "agree rejected when already refused",
			exists:           true,
			actualTargetID:   "T1",
			expectedTargetID: "T1",
			actualStatus:     apply_status.REFUSE,
			targetStatus:     apply_status.AGREE,
			wantKind:         ResolutionAlreadyProcessed,
			wantMsg:          "该申请已被拒绝",
		},
		{
			name:             "agree rejected when already blocked",
			exists:           true,
			actualTargetID:   "T1",
			expectedTargetID: "T1",
			actualStatus:     apply_status.BLOCKED,
			targetStatus:     apply_status.AGREE,
			wantKind:         ResolutionAlreadyProcessed,
			wantMsg:          "该申请已被拉黑",
		},
		{
			name:             "refuse rejected when already agreed",
			exists:           true,
			actualTargetID:   "T1",
			expectedTargetID: "T1",
			actualStatus:     apply_status.AGREE,
			targetStatus:     apply_status.REFUSE,
			wantKind:         ResolutionAlreadyProcessed,
			wantMsg:          "该申请已被同意，无法拒绝",
		},
		{
			name:             "refuse rejected when already blocked",
			exists:           true,
			actualTargetID:   "T1",
			expectedTargetID: "T1",
			actualStatus:     apply_status.BLOCKED,
			targetStatus:     apply_status.REFUSE,
			wantKind:         ResolutionAlreadyProcessed,
			wantMsg:          "该申请已被拉黑",
		},
		{
			name:             "block rejected when already agreed",
			exists:           true,
			actualTargetID:   "T1",
			expectedTargetID: "T1",
			actualStatus:     apply_status.AGREE,
			targetStatus:     apply_status.BLOCKED,
			wantKind:         ResolutionAlreadyProcessed,
			wantMsg:          "该申请已被同意，无法拉黑",
		},
		{
			name:             "block rejected when already refused",
			exists:           true,
			actualTargetID:   "T1",
			expectedTargetID: "T1",
			actualStatus:     apply_status.REFUSE,
			targetStatus:     apply_status.BLOCKED,
			wantKind:         ResolutionAlreadyProcessed,
			wantMsg:          "该申请已被拒绝，无法拉黑",
		},
		{
			name:             "still pending after version bump",
			exists:           true,
			actualTargetID:   "T1",
			expectedTargetID: "T1",
			actualStatus:     apply_status.PENDING,
			targetStatus:     apply_status.AGREE,
			wantKind:         ResolutionUnexpected,
			wantMsg:          "服务繁忙",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolveCASConflict(tc.exists, tc.actualTargetID, tc.expectedTargetID, tc.actualStatus, tc.targetStatus)
			if got.Kind != tc.wantKind || got.Message != tc.wantMsg {
				t.Fatalf("ResolveCASConflict() = %+v, want {Kind:%v Message:%q}", got, tc.wantKind, tc.wantMsg)
			}
		})
	}
}

func TestNormalizePagination(t *testing.T) {
	tests := []struct {
		page, pageSize         int
		wantPage, wantPageSize int
	}{
		{0, 0, 1, 20},
		{-3, -5, 1, 20},
		{1, 10, 1, 10},
		{2, 100, 2, 100},
		{3, 250, 3, 100},
	}
	for _, tc := range tests {
		gotPage, gotSize := NormalizePagination(tc.page, tc.pageSize)
		if gotPage != tc.wantPage || gotSize != tc.wantPageSize {
			t.Fatalf("NormalizePagination(%d, %d) = (%d, %d), want (%d, %d)",
				tc.page, tc.pageSize, gotPage, gotSize, tc.wantPage, tc.wantPageSize)
		}
	}
}
