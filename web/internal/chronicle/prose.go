package chronicle

// The phrasings each kind of entry can be told in. One is picked per entry by its key (see
// pickVariant), so the more there are, the less the Chronicle repeats itself. The common
// entries (deaths, arrivals, slayings, joinings, titles) have the most.
//
// Placeholders: {P} the player, {O} the other player, {F} a faction, {T} a title, {C} a creature
// with its article ("a wolf"), {S} a cause of death, {N} a number, {W} the world. Players are
// "they": their pronouns aren't known.
var (
	// One opener only: it comes once per realm, as the Chronicle's title line.
	proseWorldBegun = []string{"Here begins the Chronicle of {W}."}

	proseArrived = []string{
		"{P} arrived in the realm.",
		"{P} set foot in the realm for the first time.",
		"A stranger named {P} wandered into the realm.",
		"{P} came to the realm, a stranger to all.",
		"A newcomer, {P}, arrived with nothing but the clothes on their back.",
		"{P} washed up in the realm.",
		"The realm welcomed a new face: {P}.",
		"{P} took their first steps in the realm.",
		"{P} appeared on the road, a traveller from parts unknown.",
		"Word spread of a newcomer named {P}.",
		"{P} arrived, seeking their fortune.",
		"{P} joined the ranks of the realm's adventurers.",
	}

	proseSlain = []string{
		"{O} slew {P}.",
		"{P} fell by the hand of {O}.",
		"{O} struck down {P}.",
		"{P} was cut down by {O}.",
		"{O} put an end to {P}.",
		"{P} met their end at the hands of {O}.",
		"{O} bested {P} in mortal combat.",
		"{P} fell before {O}.",
		"{O} drew blood, and {P} did not rise again.",
		"{O} claimed the life of {P}.",
		"{P} crossed {O}, and paid for it.",
		"{O} sent {P} to an early grave.",
	}

	proseFactionFounded = []string{
		"{P} founded {F}.",
		"{P} raised the banner of {F}.",
		"{P} established {F}.",
		"{P} called {F} into being.",
		"Under {P}, {F} was born.",
		"{P} gathered companions under the banner of {F}.",
		"A new banner flies: {P} founded {F}.",
	}

	proseFactionJoined = []string{
		"{P} joined {F}.",
		"{P} swore fealty to {F}.",
		"{P} took up the banner of {F}.",
		"{P} pledged themselves to {F}.",
		"{P} was welcomed into the ranks of {F}.",
		"{P} cast their lot with {F}.",
		"{P} rallied to {F}.",
		"{P} entered the service of {F}.",
		"{P} found a home in {F}.",
		"{P} threw in with {F}.",
	}

	proseTitleTaken = []string{
		"{P} took the title of {T} from {O}.",
		"{P} wrested the title of {T} from {O}.",
		"{P} claimed the title of {T}, once held by {O}.",
		"{O} lost the title of {T} to {P}.",
		"{P} surpassed {O} to become {T}.",
		"{P} is now {T}; {O} must yield the title.",
		"The title of {T} passed from {O} to {P}.",
		"{P} unseated {O} as the realm's {T}.",
		"{O} is {T} no longer: {P} has outdone them.",
		"{P} snatched the title of {T} away from {O}.",
	}

	proseTitleFirst = []string{
		"{P} became the realm's first {T}.",
		"{P} was named the first {T} of the realm.",
		"{P} earned the title of {T}, the first to hold it.",
		"The title of {T} was claimed for the first time, by {P}.",
		"{P} was the first to earn the title of {T}.",
		"{P} took up the title of {T}, unclaimed until now.",
		"The realm named its first {T}: {P}.",
		"No one held the title of {T} until {P}.",
	}

	proseHours = []string{
		"{P} has spent {N} hours in the realm.",
		"{P} passed {N} hours in the realm.",
		"{P} reached {N} hours in the realm.",
		"{N} hours have passed since {P} first arrived.",
		"{P} has given the realm {N} hours of their life.",
		"{P} marked {N} hours in the realm.",
	}

	proseBlocksPlaced = []string{
		"{P} has laid {N} blocks.",
		"{P} placed their {N}th block.",
		"{P} set their {N}th block in place.",
		"{N} blocks now stand where {P} put them.",
		"{P} has built with {N} blocks.",
		"{P} laid block number {N}.",
	}

	proseDeathCreature = []string{
		"{P} was slain by {C}.",
		"{P} fell to {C}.",
		"{P} was felled by {C}.",
		"{P} was killed by {C}.",
		"{P} was torn apart by {C}.",
		"{P} was ambushed by {C}.",
		"{P} was overcome by {C}.",
		"{P} lost a fight with {C}.",
		"{P} was brought down by {C}.",
		"{P} was no match for {C}.",
		"{P} crossed paths with {C}, and did not survive.",
		"{P} fell prey to {C}.",
	}

	proseDeathFall = []string{
		"{P} fell to their death.",
		"{P} misjudged a long drop.",
		"{P} learned that the ground is unforgiving.",
		"{P} took one step too many.",
		"{P} plummeted to their doom.",
		"{P} discovered they could not fly.",
		"{P} fell from a great height.",
		"{P} lost their footing, and their life.",
		"Gravity claimed {P}.",
		"{P} found the bottom the hard way.",
	}

	proseDeathDrown = []string{
		"{P} drowned.",
		"{P} was claimed by the waters.",
		"{P} sank beneath the waves.",
		"{P} ran out of air.",
		"The deep took {P}.",
		"{P} swam too far.",
		"{P} slipped beneath the water and did not come up.",
		"{P} was lost to the water.",
	}

	proseDeathFire = []string{
		"{P} burned to death.",
		"{P} perished in flames.",
		"{P} was consumed by fire.",
		"{P} stood too close to the fire.",
		"Fire claimed {P}.",
		"{P} went up in flames.",
		"{P} was reduced to ash.",
	}

	proseDeathHunger = []string{
		"{P} starved to death.",
		"{P} wasted away from hunger.",
		"{P} forgot to eat, fatally.",
		"Hunger claimed {P}.",
		"{P} perished for want of food.",
		"{P} ran out of food, and then out of time.",
		"{P} died with an empty belly.",
	}

	proseDeathPoison = []string{
		"{P} succumbed to poison.",
		"{P} was poisoned.",
		"{P} ate something they shouldn't have.",
		"Poison claimed {P}.",
		"{P} died of a poisoning.",
		"{P} was brought low by poison.",
	}

	proseDeathOwnHand = []string{
		"{P} gave up the ghost.",
		"{P} sought a swift end.",
		"{P} chose to begin again.",
		"{P} laid down their life.",
		"{P} took the quick way back to spawn.",
		"{P} gave up and started over.",
	}

	proseDeathNamed = []string{
		"{P} perished ({S}).",
		"{P} met their end ({S}).",
		"{P} breathed their last ({S}).",
		"Death came for {P} ({S}).",
	}

	proseDeathUnknown = []string{
		"{P} perished.",
		"{P} met their end.",
		"{P} breathed their last.",
		"Death came for {P}.",
		"{P} died, and none can say how.",
		"{P} met a mysterious end.",
		"{P} passed from the realm of the living.",
	}
)
