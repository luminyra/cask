// Package caskvet reports calls inside a cask transaction callback that pass
// a context from outside the callback. Such a call does not see the
// transaction: it runs on another connection and is not rolled back.
//
//	err := db.Tx(ctx, func(txCtx context.Context) error {
//		return users.Insert(ctx, &u) // reported: ctx is not txCtx
//	})
//
// Name the callback parameter ctx so the outer context is shadowed. A
// context from an enclosing transaction callback is accepted because nested
// calls join that transaction. Callbacks passed to AfterCommit run after the
// commit and are not checked. Add a "caskvet:ignore" comment on a line to
// accept it.
package caskvet

import (
	"go/ast"
	"go/token"
	"go/types"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
	"golang.org/x/tools/go/ast/inspector"
	"golang.org/x/tools/go/types/typeutil"
)

const caskPath = "github.com/luminyra/cask"

// Analyzer reports contexts that bypass a cask transaction.
var Analyzer = &analysis.Analyzer{
	Name:     "caskvet",
	Doc:      "report calls in cask transaction callbacks that pass a context from outside the callback",
	URL:      "https://pkg.go.dev/github.com/luminyra/cask/caskvet",
	Requires: []*analysis.Analyzer{inspect.Analyzer},
	Run:      run,
}

func run(pass *analysis.Pass) (any, error) {
	ins := pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)
	var callbacks []*ast.FuncLit
	ins.Preorder([]ast.Node{(*ast.CallExpr)(nil)}, func(n ast.Node) {
		call := n.(*ast.CallExpr)
		if name := dbMethod(pass.TypesInfo, call); (name == "Tx" || name == "TxWith") && len(call.Args) > 0 {
			if lit, ok := ast.Unparen(call.Args[len(call.Args)-1]).(*ast.FuncLit); ok {
				callbacks = append(callbacks, lit)
			}
		}
	})
	if len(callbacks) == 0 {
		return nil, nil
	}

	// Contexts of transaction callbacks carry the transaction, so a nested
	// callback may use the context of the one around it.
	txContexts := make(map[types.Object]bool)
	for _, lit := range callbacks {
		if params := lit.Type.Params.List; len(params) > 0 && len(params[0].Names) > 0 {
			if obj := pass.TypesInfo.Defs[params[0].Names[0]]; obj != nil {
				txContexts[obj] = true
			}
		}
	}

	ignored := ignoredLines(pass)
	reported := make(map[token.Pos]bool)
	for _, lit := range callbacks {
		ast.Inspect(lit.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if dbMethod(pass.TypesInfo, call) == "AfterCommit" {
				// The callback runs after commit; only check the registration.
				for _, arg := range call.Args[:min(1, len(call.Args))] {
					check(pass, lit, arg, txContexts, ignored, reported)
				}
				return false
			}
			for _, arg := range call.Args {
				check(pass, lit, arg, txContexts, ignored, reported)
			}
			return true
		})
	}
	return nil, nil
}

func check(pass *analysis.Pass, lit *ast.FuncLit, arg ast.Expr, txContexts map[types.Object]bool, ignored map[string]bool, reported map[token.Pos]bool) {
	if !isContext(pass.TypesInfo.TypeOf(arg)) || reported[arg.Pos()] || ignored[lineKey(pass.Fset, arg.Pos())] {
		return
	}
	switch expr := ast.Unparen(arg).(type) {
	case *ast.Ident:
		obj := pass.TypesInfo.Uses[expr]
		if obj == nil || txContexts[obj] || (obj.Pos() >= lit.Pos() && obj.Pos() < lit.End()) {
			return
		}
		reported[arg.Pos()] = true
		pass.Reportf(arg.Pos(), "%s is declared outside the transaction callback, so this call runs outside the transaction; pass the callback's context", expr.Name)
	case *ast.CallExpr:
		if fn, ok := typeutil.Callee(pass.TypesInfo, expr).(*types.Func); ok && fn.Pkg() != nil && fn.Pkg().Path() == "context" &&
			(fn.Name() == "Background" || fn.Name() == "TODO") {
			reported[arg.Pos()] = true
			pass.Reportf(arg.Pos(), "context.%s inside a transaction callback runs outside the transaction; pass the callback's context", fn.Name())
		}
	}
}

// dbMethod returns the name of a method called on *cask.DB, or "".
func dbMethod(info *types.Info, call *ast.CallExpr) string {
	fn, ok := typeutil.Callee(info, call).(*types.Func)
	if !ok {
		return ""
	}
	recv := fn.Signature().Recv()
	if recv == nil {
		return ""
	}
	t := recv.Type()
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	named, ok := t.(*types.Named)
	if !ok || named.Obj().Name() != "DB" || named.Obj().Pkg() == nil || named.Obj().Pkg().Path() != caskPath {
		return ""
	}
	return fn.Name()
}

func isContext(t types.Type) bool {
	named, ok := t.(*types.Named)
	return ok && named.Obj().Name() == "Context" && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "context"
}

func ignoredLines(pass *analysis.Pass) map[string]bool {
	ignored := make(map[string]bool)
	for _, file := range pass.Files {
		for _, group := range file.Comments {
			for _, c := range group.List {
				if strings.Contains(c.Text, "caskvet:ignore") {
					ignored[lineKey(pass.Fset, c.Pos())] = true
				}
			}
		}
	}
	return ignored
}

func lineKey(fset *token.FileSet, pos token.Pos) string {
	p := fset.Position(pos)
	return p.Filename + ":" + strconv.Itoa(p.Line)
}
