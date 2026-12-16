package event

const (
	EventGroupCreated       = "group_created"
	EventGroupJoined        = "group_joined"
	EventGroupDismissed     = "group_dismissed"
	EventFriendBlocked      = "friend_blocked"
	EventFriendDeleted      = "friend_deleted"
	EventGroupMemberRemoved = "group_member_removed"
	EventGroupMemberLeft    = "group_member_left"
)

type GroupCreatedEvent struct {
	GroupId     string `json:"group_id"`
	OwnerId     string `json:"owner_id"`
	GroupName   string `json:"group_name"`
	GroupAvatar string `json:"group_avatar"`
}

type GroupJoinedEvent struct {
	GroupId     string `json:"group_id"`
	UserId      string `json:"user_id"`
	GroupName   string `json:"group_name"`
	GroupAvatar string `json:"group_avatar"`
}

type GroupDismissedEvent struct {
	GroupId string `json:"group_id"`
}

type FriendBlockedEvent struct {
	UserId   string `json:"user_id"`
	FriendId string `json:"friend_id"`
}

type FriendDeletedEvent struct {
	UserId   string `json:"user_id"`
	FriendId string `json:"friend_id"`
}

type GroupMemberRemovedEvent struct {
	GroupId     string   `json:"group_id"`
	OperatorId  string   `json:"operator_id"`
	MemberUuids []string `json:"member_uuids"`
}

type GroupMemberLeftEvent struct {
	GroupId string `json:"group_id"`
	UserId  string `json:"user_id"`
}
