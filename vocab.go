package jsonschema

import (
	"slices"
	"sync"
)

// CompilerContext provides helpers for
// compiling a [Vocabulary].
type CompilerContext struct {
	c *objCompiler
}

func (ctx *CompilerContext) Enqueue(schPath []string) *Schema {
	ptr := ctx.c.up.ptr
	for _, tok := range schPath {
		ptr = ptr.append(tok)
	}
	return ctx.c.enqueuePtr(ptr)
}

func (ctx *CompilerContext) EnqueueRef(ref string) (*Schema, error) {
	return ctx.c.enqueueRefVal(ref)
}

// Vocabulary defines a set of keywords, their syntax and
// their semantics.
type Vocabulary struct {
	// URL identifier for this Vocabulary.
	URL string

	// Schema that is used to validate the keywords that is introduced by this
	// vocabulary.
	Schema *Schema

	// Subschemas lists the possible locations of subschemas introduced by
	// this vocabulary.
	Subschemas []SchemaPath

	// Compile compiles the keywords(introduced by this vocabulary) in obj into [SchemaExt].
	// If obj does not contain any keywords introduced by this vocabulary, nil SchemaExt must
	// be returned.
	Compile func(ctx *CompilerContext, obj map[string]any) (SchemaExt, error)
}

// --

// SchemaExt is compled form of vocabulary.
type SchemaExt interface {
	// Validate validates v against and errors if any are reported
	// to ctx.
	Validate(ctx *ValidatorContext, v any)
}

// ValidatorContext provides helpers for [SchemaExt]. Use the supplied pointer
// without copying it. Concurrent checks must finish before the extension returns.
type ValidatorContext struct {
	vd validator
	mu sync.Mutex // protects errors and evaluation annotations shared by extension checks
}

// ValueLocation returns location of value as read-only JSON path tokens.
func (ctx *ValidatorContext) ValueLocation() []string {
	return ctx.vd.vloc
}

// Validate validates v with sch. vpath gives path of v from current context value.
func (ctx *ValidatorContext) Validate(sch *Schema, v any, vpath []string) error {
	vd := &ctx.vd
	vid := vd.scp.vid
	sameValue := len(vpath) == 0
	if sameValue {
		v = vd.v
	} else {
		vid++
	}
	// A sibling may append its own path or report errors while this branch runs.
	loc := append(slices.Clip(vd.vloc), vpath...)
	// Concurrent checks share their ancestors but must own their child scopes.
	scp := &scope{sch: sch, vid: vid, parent: vd.scp}
	track := false
	if sameValue && vd.uneval != emptyUneval {
		ctx.mu.Lock()
		track = !vd.uneval.isEmpty()
		ctx.mu.Unlock()
	}
	child := vd.child(sch, v, loc, scp, unevalFrom(v, sch, track))
	child.handleMeta()
	uneval, err := child.validate()
	if err == nil && track {
		ctx.mu.Lock()
		vd.uneval.merge(uneval)
		ctx.mu.Unlock()
	}
	return err
}

// EvaluatedProp marks given property of current object as evaluated.
func (ctx *ValidatorContext) EvaluatedProp(pname string) {
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	delete(ctx.vd.uneval.props, pname)
}

// EvaluatedItem marks items at given index of current array as evaluated.
func (ctx *ValidatorContext) EvaluatedItem(index int) {
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	delete(ctx.vd.uneval.items, index)
}

// AddError reports validation-error of given kind.
func (ctx *ValidatorContext) AddError(k ErrorKind) {
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	ctx.vd.addError(k)
}

// AddErrors reports validation-errors of given kind.
func (ctx *ValidatorContext) AddErrors(errors []*ValidationError, k ErrorKind) {
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	ctx.vd.addErrors(errors, k)
}

// AddErr reports the given err. This is typically used to report
// the error created by subschema validation.
//
// NOTE that err must be of type *ValidationError.
func (ctx *ValidatorContext) AddErr(err error) {
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	ctx.vd.addErr(err)
}

func (ctx *ValidatorContext) Equals(v1, v2 any) (bool, error) {
	b, k := equals(v1, v2)
	if k != nil {
		return false, ctx.vd.error(k)
	}
	return b, nil
}

func (ctx *ValidatorContext) Duplicates(arr []any) (int, int, error) {
	i, j, k := duplicates(arr)
	if k != nil {
		return -1, -1, ctx.vd.error(k)
	}
	return i, j, nil
}
