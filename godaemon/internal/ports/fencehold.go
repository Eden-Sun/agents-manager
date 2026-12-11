package ports

import "context"

type heldFenceKey struct{}

func WithHeldFence(ctx context.Context, fence HostFence) context.Context {
	return context.WithValue(ctx, heldFenceKey{}, fence)
}

func HoldsFence(ctx context.Context, fence HostFence) bool {
	held, ok := ctx.Value(heldFenceKey{}).(HostFence)
	return ok && held.SameAuthority(fence)
}
