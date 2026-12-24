package domain

import "sync/atomic"

// dishesHeld closes the made-to-order option while a release rolls out.
var dishesHeld atomic.Bool

// HoldDishes keeps products from being made to order, or opens the option
// again. During a rolling deploy a server without #1158 would treat a dish
// as stock when it cancels or voids a sale, which puts wrong amounts in stock
// and in the books. So the release that brings #1158 runs with
// MADE_TO_ORDER=off (fly.toml), and the next one removes that line.
func HoldDishes(hold bool) { dishesHeld.Store(hold) }

// DishesHeld reports whether a product can't be made to order yet. One that
// already is stays as it is.
func DishesHeld() bool { return dishesHeld.Load() }
