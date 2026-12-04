package main

import (
	"context"
	"errors"
	"time"

	"github.com/million-chat/mc/internal/meta"
)

var errStubMeta = errors.New("real Meta client is slice 2")

// stubMeta is slice 1's Meta: every call fails, so nothing reaches Instagram.
type stubMeta struct{}

var _ meta.Meta = stubMeta{}

func (stubMeta) PrivateReply(context.Context, int64, string, meta.Message) (meta.Result, error) {
	return meta.Result{}, errStubMeta
}
func (stubMeta) SendDM(context.Context, int64, string, meta.Message) (meta.Result, error) {
	return meta.Result{}, errStubMeta
}
func (stubMeta) PublicReply(context.Context, int64, string, string) (meta.Result, error) {
	return meta.Result{}, errStubMeta
}
func (stubMeta) FollowCheck(context.Context, int64, string) (bool, error) { return false, errStubMeta }
func (stubMeta) RecentOutgoing(context.Context, int64, string, time.Time) ([]string, error) {
	return nil, errStubMeta
}
func (stubMeta) ListComments(context.Context, int64, string, time.Time) ([]meta.Comment, error) {
	return nil, errStubMeta
}
func (stubMeta) SubscribedApps(context.Context, int64) (bool, error) { return false, errStubMeta }
func (stubMeta) Subscribe(context.Context, int64) error              { return errStubMeta }
