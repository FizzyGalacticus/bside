// Package ideas is a built-in library of round themes to help hosts get
// started.
package ideas

// Idea is a suggested round theme.
type Idea struct {
	Category    string `json:"category"`
	Title       string `json:"title"`
	Description string `json:"description"`
}

// All returns every idea, grouped by category.
func All() []Idea { return all }

var all = []Idea{
	// Moods and moments
	{"Moods and moments", "Songs for a rainy day", "Grey skies, a warm drink, nowhere to be."},
	{"Moods and moments", "Sunday morning", "Slow, soft and unhurried."},
	{"Moods and moments", "Late-night drive", "Empty roads, city lights, windows down."},
	{"Moods and moments", "Main character energy", "The song that plays while you walk in slow motion."},
	{"Moods and moments", "Guilty pleasures", "You know every word and you're not proud of it."},
	{"Moods and moments", "Songs that make you cry", "Bring tissues. No judgment."},
	{"Moods and moments", "Instant mood boost", "Guaranteed to turn a bad day around."},
	{"Moods and moments", "Calm down", "Something to slow the heart rate after a long day."},
	{"Moods and moments", "Hype song", "What you play right before something big."},
	{"Moods and moments", "Heartbreak hotel", "Breakups, longing and the aftermath."},
	{"Moods and moments", "Falling in love", "Butterflies, crushes and first dates."},
	{"Moods and moments", "Nostalgia trip", "A song that takes you straight back to a specific time and place."},

	// Places and activities
	{"Places and activities", "Road trip singalong", "Everyone in the car knows the chorus."},
	{"Places and activities", "Workout fuel", "Tempo high enough to get you through the last set."},
	{"Places and activities", "Cooking in the kitchen", "Something to chop vegetables to."},
	{"Places and activities", "Songs for focusing", "Music that helps you get work done."},
	{"Places and activities", "Summer at the beach", "Sun, sand and too much sunscreen."},
	{"Places and activities", "Cozy winter night", "Snow outside, blanket inside."},
	{"Places and activities", "Party starter", "The song that gets people off the wall and onto the floor."},
	{"Places and activities", "Last song of the night", "The one that closes out the party."},
	{"Places and activities", "Songs about a city", "A specific city, named or unmistakable."},
	{"Places and activities", "Around the world", "A song in a language other than your own."},

	// Sounds and styles
	{"Sounds and styles", "Best bass line", "Let the low end do the talking."},
	{"Sounds and styles", "Great guitar solo", "Shredding, soaring or just perfectly placed."},
	{"Sounds and styles", "No words needed", "Instrumentals only."},
	{"Sounds and styles", "Killer opening seconds", "A song that hooks you in the first ten seconds."},
	{"Sounds and styles", "Unexpected key change", "The truck driver's gear change, done right."},
	{"Sounds and styles", "Under two minutes", "Short, sharp and over before you know it."},
	{"Sounds and styles", "Epic length", "Seven minutes or longer, and worth every second."},
	{"Sounds and styles", "Best use of strings", "Violins, cellos, orchestras and string sections."},
	{"Sounds and styles", "A cappella and vocal harmony", "Voices front and center."},
	{"Sounds and styles", "Lo-fi and homemade", "Recorded in a bedroom and better for it."},
	{"Sounds and styles", "Genre you never listen to", "Step outside your comfort zone and find a gem."},

	// Stories and words
	{"Stories and words", "Songs that tell a story", "A beginning, a middle and an end."},
	{"Stories and words", "Best opening line", "The first line grabs you and won't let go."},
	{"Stories and words", "Songs with a name in the title", "Jolene, Roxanne, or someone you've never heard of."},
	{"Stories and words", "Colors in the title", "Any color, any shade."},
	{"Stories and words", "Numbers in the title", "One, two, ninety-nine..."},
	{"Stories and words", "One-word titles", "Exactly one word. No cheating with hyphens."},
	{"Stories and words", "Questions in the title", "Titles that ask something."},
	{"Stories and words", "Animals", "Songs about, or named after, an animal."},
	{"Stories and words", "Weather report", "Rain, sun, storms, snow and everything in between."},
	{"Stories and words", "Food and drink", "Songs that make you hungry or thirsty."},
	{"Stories and words", "Lyrics that hit too close to home", "A line that feels like it was written about you."},

	// Time and history
	{"Time and history", "Born the year you were", "Released in your birth year."},
	{"Time and history", "Before you were born", "Released before your birth year."},
	{"Time and history", "One-hit wonders", "An artist known for exactly one big song."},
	{"Time and history", "Deep cuts", "A great song that was never a single."},
	{"Time and history", "Debut singles", "The first single an artist ever released."},
	{"Time and history", "Songs from this year", "Released in the last twelve months."},
	{"Time and history", "Decade showdown", "Hosts pick a decade; everyone brings their best from it."},
	{"Time and history", "Songs your parents played", "Straight from the car stereo of your childhood."},

	// Challenges
	{"Challenges", "Better than the original", "A cover that beats the original."},
	{"Challenges", "Movie and TV soundtracks", "A song you know from the screen."},
	{"Challenges", "Video game music", "From a game, or that sounds like it should be."},
	{"Challenges", "Under 10,000 plays", "Find something nobody else has heard yet."},
	{"Challenges", "Same first letter as your name", "The song title starts with your initial."},
	{"Challenges", "Sampled in a hit", "A song that was later sampled by someone else."},
	{"Challenges", "Duets and collaborations", "Two or more artists sharing the mic."},
	{"Challenges", "Songs from a live show", "A live recording that beats the studio version."},
	{"Challenges", "Pick for someone else", "Choose a song you think another player will love."},
	{"Challenges", "The worst song you secretly love", "Defend it in the note."},
	{"Challenges", "Theme song for this league", "The anthem that sums up this group."},
}
