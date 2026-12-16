package applysm

import "chat_server/pkg/enum/apply/apply_status"

type TransitionDecision int8

const (
	DecisionProceed TransitionDecision = iota
	DecisionIdempotentOK
	DecisionAlreadyProcessed
)

type CASResolutionKind int8

const (
	ResolutionUnexpected CASResolutionKind = iota
	ResolutionNotFound
	ResolutionTargetMismatch
	ResolutionIdempotentOK
	ResolutionAlreadyProcessed
)

type CASResolution struct {
	Kind    CASResolutionKind
	Message string
}

func CheckTransition(curStatus, targetStatus int8) TransitionDecision {
	if curStatus == targetStatus {
		return DecisionIdempotentOK
	}
	if curStatus != apply_status.PENDING {
		return DecisionAlreadyProcessed
	}
	return DecisionProceed
}

func ResolveCASConflict(exists bool, actualTargetID, expectedTargetID string, actualStatus, targetStatus int8) CASResolution {
	if !exists {
		return CASResolution{
			Kind:    ResolutionNotFound,
			Message: "申请记录不存在",
		}
	}
	if actualTargetID != expectedTargetID {
		return CASResolution{
			Kind:    ResolutionTargetMismatch,
			Message: "目标记录不匹配",
		}
	}
	if actualStatus == targetStatus {
		return CASResolution{
			Kind:    ResolutionIdempotentOK,
			Message: "",
		}
	}
	if actualStatus != apply_status.PENDING {
		return CASResolution{
			Kind:    ResolutionAlreadyProcessed,
			Message: conflictMessage(actualStatus, targetStatus),
		}
	}
	return CASResolution{
		Kind:    ResolutionUnexpected,
		Message: "服务繁忙",
	}
}

func conflictMessage(actualStatus, targetStatus int8) string {
	switch targetStatus {
	case apply_status.AGREE:
		switch actualStatus {
		case apply_status.REFUSE:
			return "该申请已被拒绝"
		case apply_status.BLOCKED:
			return "该申请已被拉黑"
		}
	case apply_status.REFUSE:
		switch actualStatus {
		case apply_status.AGREE:
			return "该申请已被同意，无法拒绝"
		case apply_status.BLOCKED:
			return "该申请已被拉黑"
		}
	case apply_status.BLOCKED:
		switch actualStatus {
		case apply_status.AGREE:
			return "该申请已被同意，无法拉黑"
		case apply_status.REFUSE:
			return "该申请已被拒绝，无法拉黑"
		}
	}
	return "该申请已被处理，无法重复操作"
}

func NormalizePagination(page, pageSize int) (int, int) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}
	return page, pageSize
}
