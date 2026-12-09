package instance

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	api "github.com/wago-org/component-model/internal/engine"
)

// entryKind discriminates the kinds of values a handleTable can hold. Today
// there is exactly one (entryResource); the Canonical ABI's single
// per-instance handle table (testdata/definitions.py's `ComponentInstance
// .handles`, typed `Table[ResourceHandle | Waitable | WaitableSet |
// ErrorContext]`) also holds waitables, waitable sets, error contexts, and
// stream/future ends in that same index space. Those kinds are added by
// later Phase 1 work, not here -- entryKind exists now so the table's shape
// does not have to change again when they land.
type entryKind uint8

const (
	entryResource     entryKind = iota
	entryWaitableSet            // *waitableSet (canon waitable-set.new)
	entrySubtask                // *subtask, itself a Waitable (async-lowered call in flight)
	entryStreamEnd              // *streamEnd (Phase 2)
	entryFutureEnd              // *futureEnd (Phase 2)
	entryErrorContext           // *errorContext (Phase 2)
)

// tableEntry is anything a handleTable slot can hold. resourceEntry is the
// only implementer today.
type tableEntry interface {
	entryKind() entryKind
}

// resourceEntry is one live handle in a handleTable: the host-side
// representation it refers to, whether the handle owns that representation
// (as opposed to merely borrowing it), and how many outstanding loans have
// been lent out from it (mirrors the Canonical ABI's ResourceHandle --
// testdata/definitions.py's `rep`, `own`, and `num_lends` fields).
type resourceEntry struct {
	typeIdx   uint32 // resource type this handle was minted for
	rep       uint32
	own       bool
	lendCount int

	// borrowScope mirrors ResourceHandle.borrow_scope (Phase 3): the callee
	// task this borrow handle is scoped to. nil for every own handle, and
	// for a borrow handle minted via NewBorrow (host-minted, unscoped -- see
	// NewBorrow's doc and the handleTable doc comment's retained-deviation
	// entry). Non-nil only for a borrow minted via NewBorrowScoped -- the
	// composition delegate's cross-instance lower_borrow (composition.go).
	borrowScope *task
}

// entryKind implements tableEntry.
func (*resourceEntry) entryKind() entryKind { return entryResource }

// handleTable is a per-instance table mapping an i32 handle to a tableEntry,
// mirroring the Canonical ABI's `Table` (testdata/definitions.py's Table and
// the canon_resource_* functions) -- the reference's single index space that
// also holds waitables, waitable sets, error contexts, and stream/future ends
// (see entryKind). Only resourceEntry exists today; add and lookup below
// deal exclusively in resourceEntry, so nothing else here changes behavior
// until a later Phase 1 change starts storing other kinds. One handleTable is
// shared by every resource type declared or used by a single Instance;
// resourceEntry values are tagged with the resource type they belong to
// (comp.Types index of the ResourceDesc) so cross-type handle confusion
// (canon_resource_rep/drop's `trap_if(h.rt is not rt)`) is detected.
//
// Handle numbering starts at 1 (0 is never allocated), matching the
// reference Table, which reserves index 0 by seeding its backing array with
// a single nil entry.
//
// ponytail: this is the M4 STEP 1 ceiling, not the full spec:
//
//   - No cross-instance handle transfer. The Canonical ABI lets an own<T>
//     handle move between component instances (lift_own/lower_own operate on
//     whichever instance's table the current call context names). wazy does
//     not yet track "which instance implements resource type T" across
//     instance boundaries, so every handle a given Instance's table hands
//     out is only ever resolved against that same Instance's table -- there
//     is no operation that moves a handle, or the rep it names, to another
//     Instance's table.
//
//   - No borrow_scope / Task lifetime tracking for LEND accounting (the
//     num_lends bookkeeping above): lifting a borrow<T> HOST-IMPORT argument
//     increments the *lent-from* handle's num_lends for the duration of that
//     one call, and releases it automatically when the call returns. wazy
//     does not model a host-import call as a Task, so this package cannot
//     safely auto-release that lend at "the end of the call" -- there is no
//     such hook. Lend/Unlend below exist and are tested (so the accounting
//     primitive is ready), but nothing in the host-import lift/lower wiring
//     calls Lend automatically; a lend, once taken, must be released
//     explicitly via Unlend (async host imports instead use
//     subtask.addLender/deliverResolve -- see async_host_import.go).
//
//   - Host-minted borrows are deliberately unscoped (Phase 3's retained
//     deviation, docs/component-model-async-phase3-design.md §4.3): a
//     GUEST-facing borrow<T> handle minted for a cross-instance composition
//     call IS call-scoped (resourceEntry.borrowScope, NewBorrowScoped,
//     Drop's borrow arm below -- the reference's `lower_borrow` +
//     `canon_resource_drop`'s borrow arm), but a borrow<T> handle the HOST
//     mints directly (WASI results, resource hooks -- NewBorrow) is not tied
//     to any call and the guest holds it long-term; dropping one is refused
//     rather than guessed at (see Drop's borrowScope == nil arm).
//
//   - No destructors. canon_resource_drop's dtor-call step (running the
//     resource type's declared destructor when a fully-owned handle is
//     dropped with no outstanding lends) is not implemented; Drop just
//     removes the table entry. The host is responsible for freeing whatever
//     the rep names.
type handleTable struct {
	mu      sync.Mutex
	entries []tableEntry // handle h is stored at h-1; nil slots are listed in free
	limit   uint32

	// free holds handle indices returned by Drop/TakeOwn, reused before entries
	// grows. The most recently freed index is reused first, as in the
	// reference Table's free list (definitions.py's Table.free).
	free []uint32

	// dtors maps a resource type tag to the destructor run when a handle of that
	// tag is dropped by canon resource.drop. A GUEST-defined resource's dtor
	// invokes its core func (registered lazily -- see resourceDtor -- because the
	// dtor's own module may not be instantiated when a `start` section triggers
	// the first drop); a HOST-provided resource's dtor is a Go callback (drop
	// accounting). nil callback means drop just removes the entry.
	dtors map[uint32]func(ctx context.Context, rep uint32) error
	// hostDtors distinguishes callbacks safe and required to run during
	// Instance.Close from guest destructors, which execute wasm and are not
	// entered during teardown.
	hostDtors map[uint32]bool
	closed    bool

	// names maps a resource type tag to the WIT name it was registered under
	// (withResourceTag), used only to make this table's errors legible: a
	// tag is an internal number that means nothing to someone reading a trap,
	// whereas "network (wasi:sockets/network)" names the thing the guest
	// actually asked for. Populated once per instance by setResourceNames;
	// nil (every tag unnamed) is valid and degrades to bare numbers.
	names map[uint32]string
}

// setResourceNames records tag -> WIT name for this table's error messages,
// inverting the config's (iface, name) -> tag registrations. A tag registered
// under several interfaces keeps the first name seen; the point is a legible
// label, not a canonical one.
func (t *handleTable) setResourceNames(tags map[importKey]uint32) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.names == nil {
		t.names = make(map[uint32]string, len(tags))
	}
	for key, tag := range tags {
		if _, taken := t.names[tag]; !taken {
			t.names[tag] = fmt.Sprintf("%s (%s)", key.name, key.iface)
		}
	}
}

// typeName renders a resource type tag for an error message: its registered
// WIT name when there is one, else the bare tag. Callers must NOT hold t.mu.
func (t *handleTable) typeName(typeIdx uint32) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.typeNameLocked(typeIdx)
}

// shortTypeName is typeName without the interface qualifier, for a caller
// that wraps an error this table already fully named -- so "borrow<network>
// arg: unknown handle index 15 for network (wasi:sockets/network): ..." reads
// once rather than twice.
func (t *handleTable) shortTypeName(typeIdx uint32) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if n, ok := t.names[typeIdx]; ok {
		if i := strings.IndexByte(n, ' '); i > 0 {
			return n[:i]
		}
		return n
	}
	return fmt.Sprintf("resource type %d", typeIdx)
}

// typeNameLocked is typeName's body for callers already holding t.mu.
func (t *handleTable) typeNameLocked(typeIdx uint32) string {
	if n, ok := t.names[typeIdx]; ok {
		return n
	}
	return fmt.Sprintf("resource type %d", typeIdx)
}

// liveCountLocked reports how many live handles this table holds for typeIdx.
// Only ever called on an error path, so the scan costs nothing in practice.
func (t *handleTable) liveCountLocked(typeIdx uint32) int {
	n := 0
	for _, raw := range t.entries {
		if e, ok := raw.(*resourceEntry); ok && e.typeIdx == typeIdx {
			n++
		}
	}
	return n
}

// registerDtor records the destructor callback for a resource type tag.
func (t *handleTable) registerDtor(typeIdx uint32, dtor func(ctx context.Context, rep uint32) error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.dtors == nil {
		t.dtors = make(map[uint32]func(ctx context.Context, rep uint32) error)
	}
	t.dtors[typeIdx] = dtor
	delete(t.hostDtors, typeIdx)
}

func (t *handleTable) registerHostDtor(typeIdx uint32, dtor func(ctx context.Context, rep uint32) error) {
	t.registerDtor(typeIdx, dtor)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.hostDtors == nil {
		t.hostDtors = make(map[uint32]bool)
	}
	t.hostDtors[typeIdx] = true
}

// dtorFor returns the destructor callback registered for a resource type tag,
// or nil.
func (t *handleTable) dtorFor(typeIdx uint32) func(ctx context.Context, rep uint32) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.dtors[typeIdx]
}

// resourceDtor wraps a lazily-resolved guest destructor core func as a dtor
// callback. resolve is called at drop time (its module is up by then); a nil
// resolution is an error because a declared destructor may never be omitted.
func resourceDtor(resolve func() api.Function) func(context.Context, uint32) error {
	return func(ctx context.Context, rep uint32) error {
		fn := resolve()
		if fn == nil {
			return fmt.Errorf("declared guest resource destructor is unavailable")
		}
		_, err := fn.Call(ctx, uint64(rep))
		return err
	}
}

// newHandleTable returns an empty handleTable, ready to allocate handles
// starting at 1, bounded by a conservative default handle limit.
func newHandleTable() *handleTable {
	return &handleTable{limit: defaultHandleTableLimit}
}

const (
	// defaultHandleTableLimit prevents unbounded handle-table heap growth from
	// untrusted guests while giving normal components ample headroom.
	defaultHandleTableLimit = 4096
	// Canonical ABI async results reserve four bits for their subtask state.
	maxHandleTableEntries = 1<<28 - 1
)

var (
	errHandleTableClosed = errors.New("component: handle table is closed")
	errHandleTableFull   = errors.New("component: handle table capacity exceeded")
)

// SetLimit sets the maximum number of live handles in this instance.
// Existing handles remain valid. Zero prevents new allocations.
func (t *handleTable) SetLimit(max uint32) error {
	if max > maxHandleTableEntries {
		return fmt.Errorf("component: handle table limit %d exceeds %d", max, maxHandleTableEntries)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return errHandleTableClosed
	}
	t.limit = max
	return nil
}

func (t *handleTable) add(typeIdx, rep uint32, own bool) (uint32, error) {
	return t.addEntry(&resourceEntry{typeIdx: typeIdx, rep: rep, own: own})
}

func (t *handleTable) addEntry(e tableEntry) (uint32, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return 0, errHandleTableClosed
	}
	if uint32(len(t.entries)-len(t.free)) >= t.limit {
		return 0, errHandleTableFull
	}
	return t.addEntryLocked(e), nil
}

func (t *handleTable) addEntryPair(first, second tableEntry) (uint32, uint32, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return 0, 0, errHandleTableClosed
	}
	if uint32(len(t.entries)-len(t.free))+2 > t.limit {
		return 0, 0, errHandleTableFull
	}
	return t.addEntryLocked(first), t.addEntryLocked(second), nil
}

// addEntryLocked consumes checked capacity, reusing a free index first.
func (t *handleTable) addEntryLocked(e tableEntry) uint32 {
	if n := len(t.free); n > 0 {
		h := t.free[n-1]
		t.free = t.free[:n-1]
		t.entries[h-1] = e
		return h
	}
	t.entries = append(t.entries, e)
	return uint32(len(t.entries))
}

// close drains the table atomically and invokes every live owned host
// resource destructor exactly once. Guest destructors are deliberately not
// run: they execute wasm after teardown has begun. The first callback error is
// returned after all remaining callbacks have had a chance to clean up.
func (t *handleTable) close(ctx context.Context) error {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return nil
	}
	t.closed = true
	entries := t.entries
	t.entries = nil
	t.free = nil
	var pending []struct {
		dtor func(context.Context, uint32) error
		rep  uint32
	}
	for _, raw := range entries {
		e, ok := raw.(*resourceEntry)
		if !ok || !e.own || !t.hostDtors[e.typeIdx] {
			continue
		}
		if dtor := t.dtors[e.typeIdx]; dtor != nil {
			pending = append(pending, struct {
				dtor func(context.Context, uint32) error
				rep  uint32
			}{dtor: dtor, rep: e.rep})
		}
	}
	t.mu.Unlock()

	var closeErr error
	for _, item := range pending {
		if err := item.dtor(ctx, item.rep); err != nil {
			closeErr = errors.Join(closeErr, err)
		}
	}
	return closeErr
}

// entryAt returns the raw table entry at handle h, regardless of kind, or
// false if h is not currently allocated. Like lookup, callers must hold
// t.mu.
func (t *handleTable) entryAt(h uint32) (tableEntry, bool) {
	index := h - 1
	if index >= uint32(len(t.entries)) {
		return nil, false
	}
	e := t.entries[index]
	return e, e != nil
}

// getEntry returns the entry at h without removing it (reference Table.get),
// taking the lock itself. Unlike entryAt, safe to call without holding t.mu.
func (t *handleTable) getEntry(h uint32) (tableEntry, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.entryAt(h)
}

// removeEntry removes and returns the entry at h (reference Table.remove),
// pushing h onto the free list for guest-observable reuse. Used by the async
// builtins that retire a table entry regardless of kind (waitable-set.drop,
// subtask.drop); resource handles retire through Drop/DropOwned, which also
// enforce their own-only/lend guards.
func (t *handleTable) removeEntry(h uint32) (tableEntry, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.entryAt(h)
	if !ok {
		return nil, false
	}
	t.removeEntryLocked(h)
	return e, true
}

// removeEntryLocked frees a known live slot while retaining its index.
func (t *handleTable) removeEntryLocked(h uint32) {
	t.entries[h-1] = nil
	t.free = append(t.free, h)
}

// NewOwn allocates a new owning handle for rep under resource type typeIdx.
// Mirrors canon_resource_new (and lower_own, when a host result is lowered
// back into an own<T>). It returns zero if allocation fails.
func (t *handleTable) NewOwn(typeIdx, rep uint32) uint32 {
	h, _ := t.TryNewOwn(typeIdx, rep)
	return h
}

// TryNewOwn allocates an owning handle, returning an error if the table is
// full or closed. A failed allocation leaves ownership of rep with the caller.
func (t *handleTable) TryNewOwn(typeIdx, rep uint32) (uint32, error) {
	return t.add(typeIdx, rep, true)
}

// NewBorrow allocates a new non-owning handle for rep under resource type
// typeIdx. See the handleTable doc comment: unlike the full Canonical ABI,
// this handle is not tied to a call/borrow scope. It can be read via Rep but
// -- deliberately, see Drop -- can never be dropped through this table; the
// host that minted it is responsible for its lifetime. It returns zero if
// allocation fails.
func (t *handleTable) NewBorrow(typeIdx, rep uint32) uint32 {
	h, _ := t.TryNewBorrow(typeIdx, rep)
	return h
}

// TryNewBorrow is NewBorrow with an explicit allocation error.
func (t *handleTable) TryNewBorrow(typeIdx, rep uint32) (uint32, error) {
	return t.add(typeIdx, rep, false)
}

// NewBorrowScoped mints a borrow handle in THIS (the callee's) table, scoped
// to scope -- mirrors lower_borrow's minting arm (definitions.py ~1813-1815).
// Unlike NewBorrow, this handle CAN be dropped by the guest (Drop's borrow
// arm below); dropping it releases the loan by decrementing scope.numBorrows,
// and scope's own exit (task.return / task.cancel) traps if any minted-here
// borrow is still outstanding when the callee tries to resolve. scope must be
// non-nil -- a nil scope would be indistinguishable from a host-minted
// unscoped borrow (see NewBorrow), silently defeating the exit trap.
func (t *handleTable) NewBorrowScoped(typeIdx, rep uint32, scope *task) (uint32, error) {
	if scope == nil {
		panic("BUG: NewBorrowScoped called with a nil scope")
	}
	h, err := t.addEntry(&resourceEntry{typeIdx: typeIdx, rep: rep, own: false, borrowScope: scope})
	if err == nil {
		scope.numBorrows++
	}
	return h, err
}

// discardUnenteredBorrows rolls back lowering before the callee has received
// its arguments. Because the callee never entered, it cannot have lent any
// of these borrows to a subtask.
func (t *handleTable) discardUnenteredBorrows(scope *task) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for index, raw := range t.entries {
		entry, ok := raw.(*resourceEntry)
		if ok && entry.borrowScope == scope {
			t.removeEntryLocked(uint32(index) + 1)
			scope.numBorrows--
			if scope.numBorrows == 0 {
				break
			}
		}
	}
}

// lookup resolves handle h, requiring it to exist, name a resourceEntry (as
// opposed to some other entryKind a later phase adds), and belong to
// resource type typeIdx. Callers must hold t.mu.
func (t *handleTable) lookup(typeIdx, h uint32) (*resourceEntry, error) {
	raw, ok := t.entryAt(h)
	if !ok {
		// Name the resource and say how many of them are live, because those
		// two facts separate the three ways to get here and the reader cannot
		// tell them apart from a bare index: none live at all means the guest
		// passed a handle this component instance never issued; some live
		// means it passed a stale or already-dropped one.
		if live := t.liveCountLocked(typeIdx); live == 0 {
			return nil, fmt.Errorf("unknown handle index %d for %s: this component instance holds no handles of that resource, so it was never returned by a host call here", h, t.typeNameLocked(typeIdx))
		} else {
			return nil, fmt.Errorf("unknown handle index %d for %s: %d handle(s) of that resource are live, so this one was already dropped or never existed", h, t.typeNameLocked(typeIdx), live)
		}
	}
	e, ok := raw.(*resourceEntry)
	if !ok {
		return nil, fmt.Errorf("handle %d is not a resource handle (expected %s)", h, t.typeNameLocked(typeIdx))
	}
	if e.typeIdx != typeIdx {
		return nil, fmt.Errorf("handle %d belongs to %s, not %s", h, t.typeNameLocked(e.typeIdx), t.typeNameLocked(typeIdx))
	}
	return e, nil
}

// Rep returns the host representation handle h refers to, without consuming
// it. Works for both own and borrow handles (mirrors canon_resource_rep,
// which does not distinguish). Fails loud on an unknown handle -- which also
// covers a handle that has already been dropped, since Drop/TakeOwn remove
// the entry entirely, matching the reference Table.remove -- or a handle
// minted for a different resource type.
func (t *handleTable) Rep(typeIdx, h uint32) (uint32, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, err := t.lookup(typeIdx, h)
	if err != nil {
		return 0, err
	}
	return e.rep, nil
}

// TakeOwn consumes an owning handle, removing it from the table and
// returning the rep it named (mirrors lift_own: ownership transfers to the
// caller). Fails loud if the handle is unknown, belongs to a different
// resource type, is a borrow (not own) handle, or has outstanding lends.
func (t *handleTable) TakeOwn(typeIdx, h uint32) (uint32, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, err := t.lookupTransferableOwn(typeIdx, h)
	if err != nil {
		return 0, err
	}
	t.removeEntryLocked(h)
	return e.rep, nil
}

func (t *handleTable) checkOwnTransfer(typeIdx, h uint32) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, err := t.lookupTransferableOwn(typeIdx, h)
	return err
}

func (t *handleTable) lookupTransferableOwn(typeIdx, h uint32) (*resourceEntry, error) {
	e, err := t.lookup(typeIdx, h)
	if err != nil {
		return nil, err
	}
	if !e.own {
		return nil, fmt.Errorf("handle %d is a borrow, not an own handle", h)
	}
	if e.lendCount != 0 {
		return nil, fmt.Errorf("handle %d has %d outstanding borrow(s)", h, e.lendCount)
	}
	return e, nil
}

// Drop removes handle h (mirrors canon_resource_drop). It fails loud if the
// handle is unknown, belongs to a different resource type, or has
// outstanding lends -- checked before the own/borrow split, matching the
// reference's own check order (definitions.py canon_resource_drop ~2314,
// before its own/else branch at ~2317-2324) -- so a lent-out borrow cannot be
// dropped out from under its lender.
//
// A borrow handle (Phase 3) is then dropped by releasing its call scope's
// loan (borrowScope.numBorrows--) rather than running a destructor. A
// host-minted, unscoped borrow (NewBorrow, borrowScope == nil) still cannot
// be dropped through this table -- see the handleTable doc comment.
func (t *handleTable) Drop(typeIdx, h uint32) error {
	_, _, err := t.dropCanonical(typeIdx, h)
	return err
}

// dropCanonical removes the handle and snapshots its destructor and
// representation together. The caller runs the destructor outside the lock,
// where it may re-enter the component and use the handle table again.
func (t *handleTable) dropCanonical(typeIdx, h uint32) (uint32, func(context.Context, uint32) error, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, err := t.lookup(typeIdx, h)
	if err != nil {
		return 0, nil, err
	}
	if e.lendCount != 0 {
		return 0, nil, fmt.Errorf("handle %d has %d outstanding borrow(s), cannot drop", h, e.lendCount)
	}
	var dtor func(context.Context, uint32) error
	if !e.own {
		if e.borrowScope == nil {
			return 0, nil, fmt.Errorf("handle %d is a borrow with no owning call scope; host-minted borrows cannot be dropped by the guest", h)
		}
		e.borrowScope.numBorrows--
	} else {
		dtor = t.dtors[typeIdx]
	}
	t.removeEntryLocked(h)
	return e.rep, dtor, nil
}

// DropOwned removes an owning handle by handle alone (the resource type is not
// known to the caller -- a host dropping a guest resource it received), first
// returning the rep so the caller can run the guest destructor against it. It
// fails loud if the handle is unknown, is a borrow, or has outstanding lends
// (the same guards as Drop). The removal happens only on success.
func (t *handleTable) DropOwned(h uint32) (rep uint32, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	raw, ok := t.entryAt(h)
	if !ok {
		return 0, fmt.Errorf("handle %d does not name a live resource", h)
	}
	e, ok := raw.(*resourceEntry)
	if !ok {
		return 0, fmt.Errorf("handle %d is not a resource handle", h)
	}
	if !e.own {
		return 0, fmt.Errorf("handle %d is a borrow, not an own handle", h)
	}
	if e.lendCount != 0 {
		return 0, fmt.Errorf("handle %d has %d outstanding borrow(s), cannot drop", h, e.lendCount)
	}
	t.removeEntryLocked(h)
	return e.rep, nil
}

// dropOwnedWithDtor validates and removes an owning handle atomically under
// t.mu before invoking its destructor, preventing re-entrant or concurrent
// double-drop of the same handle.
func (t *handleTable) dropOwnedWithDtor(ctx context.Context, h uint32) (typeIdx, rep uint32, guestDtor bool, err error) {
	t.mu.Lock()
	raw, ok := t.entryAt(h)
	if !ok {
		t.mu.Unlock()
		return 0, 0, false, fmt.Errorf("handle %d does not name a live resource", h)
	}
	e, ok := raw.(*resourceEntry)
	if !ok {
		t.mu.Unlock()
		return 0, 0, false, fmt.Errorf("handle %d is not a resource handle", h)
	}
	if !e.own {
		t.mu.Unlock()
		return 0, 0, false, fmt.Errorf("handle %d is a borrow, not an own handle", h)
	}
	if e.lendCount != 0 {
		t.mu.Unlock()
		return 0, 0, false, fmt.Errorf("handle %d has %d outstanding borrow(s), cannot drop", h, e.lendCount)
	}
	typeIdx, rep = e.typeIdx, e.rep
	dtor := t.dtors[typeIdx]
	guestDtor = dtor != nil && !t.hostDtors[typeIdx]
	// Clear the slot without recycling the handle index while dtor runs so
	// neither re-entrant guest code nor concurrent Close can double-drop rep.
	t.entries[h-1] = nil
	t.mu.Unlock()

	if dtor != nil {
		if err := dtor(ctx, rep); err != nil {
			t.mu.Lock()
			if !t.closed && int(h-1) < len(t.entries) && t.entries[h-1] == nil {
				t.entries[h-1] = e
			}
			t.mu.Unlock()
			return typeIdx, rep, guestDtor, err
		}
	}

	t.mu.Lock()
	if !t.closed && int(h-1) < len(t.entries) && t.entries[h-1] == nil {
		t.free = append(t.free, h)
	}
	t.mu.Unlock()
	return typeIdx, rep, guestDtor, nil
}

// Lend increments h's outstanding-lend count, blocking TakeOwn/Drop until
// released via Unlend. This is the accounting primitive canon_resource_drop
// and lift_own check (`trap_if(h.num_lends != 0)`); see the handleTable doc
// comment for why nothing in this package calls it automatically yet.
func (t *handleTable) Lend(typeIdx, h uint32) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, err := t.lookup(typeIdx, h)
	if err != nil {
		return err
	}
	e.lendCount++
	return nil
}

// entryForLend resolves handle h (of resource type typeIdx) to its
// *resourceEntry for a caller that will manage a lend's lifetime itself via
// subtask.addLender/deliverResolve, rather than releasing it through Unlend
// keyed by (typeIdx, handle) once the immediate call returns -- the sync host
// import wrapper's pattern (buildHostWrapper's defer Unlend). An async host
// import's borrow<T> arg must instead stay lent until its subtask's resolve
// is DELIVERED (liftAsyncHostArgsPlanned, async_host_import.go), which can be
// long after this call returns, so the caller needs the live *resourceEntry
// pointer to release later rather than a (typeIdx, handle) pair that could,
// by then, name a different handle entirely (index reuse via the free list).
// Does not touch lendCount itself -- the caller increments it via addLender.
func (t *handleTable) entryForLend(typeIdx, h uint32) (*resourceEntry, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.lookup(typeIdx, h)
}

// Unlend reverses a Lend. Fails loud if h has no outstanding lends to
// release.
func (t *handleTable) Unlend(typeIdx, h uint32) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, err := t.lookup(typeIdx, h)
	if err != nil {
		return err
	}
	if e.lendCount == 0 {
		return fmt.Errorf("handle %d has no outstanding lends to release", h)
	}
	e.lendCount--
	return nil
}
