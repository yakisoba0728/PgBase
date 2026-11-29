package query

import "time"

// atMacroTime returns the plan with every filter time macro (@now,
// @todayStart, @minute, ...) resolved against one reference time instead of
// the wall clock at parse time. A cursor traversal resolves them at its first
// page's operation time, which the signed cursor expiry carries, so every page
// applies the same bound and the cursor's query fingerprint, computed from the
// resolved values, still matches on continuation.
func (p rootPlan) atMacroTime(now time.Time) rootPlan {
	if filter, changed := filterAtMacroTime(p.filter, now); changed {
		p.filter = filter
	}
	if filter, changed := plannedFilterAtMacroTime(p.relation.filter, now); changed {
		p.relation.filter = filter
	}
	return p
}

func literalAtMacroTime(literal filterLiteral, now time.Time) (filterLiteral, bool) {
	if literal.macro == "" {
		return literal, false
	}
	resolved, ok := filterTimeMacro(literal.macro, now)
	if !ok {
		return literal, false
	}
	return resolved, true
}

func filterAtMacroTime(node filterNode, now time.Time) (filterNode, bool) {
	switch typed := node.(type) {
	case filterAnd:
		children, changed := filterChildrenAtMacroTime(typed.children, now)
		return filterAnd{children: children}, changed
	case filterOr:
		children, changed := filterChildrenAtMacroTime(typed.children, now)
		return filterOr{children: children}, changed
	case filterComparison:
		return comparisonAtMacroTime(typed, now)
	default:
		return node, false
	}
}

func filterChildrenAtMacroTime(children []filterNode, now time.Time) ([]filterNode, bool) {
	var rebound []filterNode
	for index, child := range children {
		next, changed := filterAtMacroTime(child, now)
		if !changed {
			continue
		}
		if rebound == nil {
			rebound = append([]filterNode(nil), children...)
		}
		rebound[index] = next
	}
	if rebound == nil {
		return children, false
	}
	return rebound, true
}

func comparisonAtMacroTime(comparison filterComparison, now time.Time) (filterComparison, bool) {
	value, changed := literalAtMacroTime(comparison.value, now)
	comparison.value = value
	if comparison.function != nil {
		var args []filterOperand
		for index, arg := range comparison.function.args {
			literal, argChanged := literalAtMacroTime(arg.literal, now)
			if !argChanged {
				continue
			}
			if args == nil {
				args = append([]filterOperand(nil), comparison.function.args...)
			}
			args[index].literal = literal
		}
		if args != nil {
			comparison.function = &filterFunction{name: comparison.function.name, args: args}
			changed = true
		}
	}
	return comparison, changed
}

func plannedFilterAtMacroTime(filter *plannedRelationFilter, now time.Time) (*plannedRelationFilter, bool) {
	if filter == nil {
		return nil, false
	}
	if filter.comparison != nil {
		comparison, changed := plannedComparisonAtMacroTime(*filter.comparison, now)
		if !changed {
			return filter, false
		}
		return &plannedRelationFilter{separator: filter.separator, comparison: &comparison}, true
	}
	var children []*plannedRelationFilter
	for index, child := range filter.children {
		next, changed := plannedFilterAtMacroTime(child, now)
		if !changed {
			continue
		}
		if children == nil {
			children = append([]*plannedRelationFilter(nil), filter.children...)
		}
		children[index] = next
	}
	if children == nil {
		return filter, false
	}
	return &plannedRelationFilter{separator: filter.separator, children: children}, true
}

func plannedComparisonAtMacroTime(comparison plannedRelationComparison, now time.Time) (plannedRelationComparison, bool) {
	input, changed := comparisonAtMacroTime(comparison.input, now)
	comparison.input = input
	if comparison.function != nil {
		var arguments []plannedFunctionArgument
		for index, argument := range comparison.function.arguments {
			literal, argumentChanged := literalAtMacroTime(argument.literal, now)
			if !argumentChanged {
				continue
			}
			if arguments == nil {
				arguments = append([]plannedFunctionArgument(nil), comparison.function.arguments...)
			}
			arguments[index].literal = literal
		}
		if arguments != nil {
			function := *comparison.function
			function.arguments = arguments
			comparison.function = &function
			changed = true
		}
	}
	return comparison, changed
}
