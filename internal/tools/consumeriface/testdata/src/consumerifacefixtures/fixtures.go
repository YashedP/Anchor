package consumerifacefixtures

type UnusedInterface interface {
	Unused() // want "UnusedInterface.Unused is declared but not used by this package"
}

type UsedByMethodValue interface {
	Used()
}

func callMethodValue(value UsedByMethodValue) {
	_ = value.Used
	value.Used()
}

type UsedByMethodExpression interface {
	Expr()
}

func callMethodExpression(value UsedByMethodExpression) {
	call := UsedByMethodExpression.Expr
	call(value)
}

type ConcreteOnly interface {
	ConcreteCallOnly() // want "ConcreteOnly.ConcreteCallOnly is declared but not used by this package"
}

type concrete struct{}

func (concrete) ConcreteCallOnly() {}

func callConcrete(value concrete) {
	value.ConcreteCallOnly()
}

// consumeriface:ignore
type IgnoredType interface {
	Ignored()
}

// consumeriface:ignore
type IgnoredSingleDecl interface {
	Ignored()
}

// consumeriface:ignore
type (
	MultiDeclFirst interface {
		First() // want "MultiDeclFirst.First is declared but not used by this package"
	}
	MultiDeclSecond interface {
		Second() // want "MultiDeclSecond.Second is declared but not used by this package"
	}
)

type Constraint interface {
	~int | ~string
}

type GenericConsumer[T any] interface {
	Transform(T) T
}

func callGeneric(value GenericConsumer[string]) {
	value.Transform("input")
}

type EmbeddedBase interface {
	Base() // want "EmbeddedBase.Base is declared but not used by this package"
}

type EmbeddedConsumer interface {
	EmbeddedBase
	Own() // want "EmbeddedConsumer.Own is declared but not used by this package"
}
