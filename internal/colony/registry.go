package colony

// sampleFuncs lists the colony views that publish /metrics series.
func (s *Service) sampleFuncs() []sampleFunc {
	return []sampleFunc{
		{"tremble", s.trembleSamples},
		{"dance", s.danceSamples},
		{"handoffs", s.handoffSamples},
		{"role_mix", s.roleMixSamples},
		{"stigmergy", s.stigmergySamples},
		{"queenright", s.queenrightSamples},
		{"smoker", s.smokerSamples},
		{"guard", s.guardSamples},
		{"drift", s.driftSamples},
		{"homeostasis", s.homeostasisSamples},
		{"efficiency", s.efficiencySamples},
		{"stores", s.storesSamples},
		{"nuc", s.nucSamples},
		{"decisions", s.decisionSamples},
		{"peril", s.perilSamples},
		{"incidents", s.incidentSamples},
		{"hygiene", s.hygieneSamples},
		{"marginal", s.marginalSamples},
		{"slack", s.slackSamples},
		{"exploration", s.explorationSamples},
		{"parcels", s.parcelSamples},
		{"damage", s.damageSamples},
	}
}
