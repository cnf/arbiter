package types

// MaxNestedGroups is how many group aliases may be nested, counting the
// outermost. Config load refuses more and the resolver stops there, so both
// must use this number (#163).
const MaxNestedGroups = 5
