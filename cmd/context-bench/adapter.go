package main

import (
	"github.com/rlancaster243/context-and-routing-engine/pkg/ctxengine"
	"github.com/rlancaster243/context-and-routing-engine/pkg/routing"
)

// routingParams carries the caller-supplied routing fields of a session.
type routingParams struct {
	ID              string
	Difficulty      string
	Risk            string
	MaxCostMicroUSD int64
	MaxOutputTokens int64
}

func paramsOf(r fixtureRouting) routingParams {
	return routingParams{
		ID:              r.ID,
		Difficulty:      r.Difficulty,
		Risk:            r.Risk,
		MaxCostMicroUSD: r.MaxCostMicroUSD,
		MaxOutputTokens: r.MaxOutputTokens,
	}
}

// toRoutingRequest is the boundary adapter from the context engine's
// domain-native AssembledPrompt to a routing.Request. SystemPrompt becomes
// SystemPrefix and every message is mapped one-to-one in order.
func toRoutingRequest(p ctxengine.AssembledPrompt, rp routingParams) routing.Request {
	msgs := make([]routing.Message, len(p.Messages))
	for i, m := range p.Messages {
		msgs[i] = routing.Message{Role: m.Role, Content: m.Content}
	}
	return routing.Request{
		ID:              rp.ID,
		SystemPrefix:    p.SystemPrompt,
		Messages:        msgs,
		Difficulty:      routing.Difficulty(rp.Difficulty),
		Risk:            routing.RiskClass(rp.Risk),
		MaxCostMicroUSD: rp.MaxCostMicroUSD,
		MaxOutputTokens: rp.MaxOutputTokens,
	}
}
