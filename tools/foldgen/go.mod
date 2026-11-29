// Module foldgen generates the folded-form table of pkg/materialize and the
// fold vectors of test/vectors from golang.org/x/text. It is a module of its
// own so that golang.org/x/text stays an indirect dependency of
// github.com/lennylabs/podium: the generated table, and never the library,
// is what the consumers run.
module github.com/lennylabs/podium/tools/foldgen

go 1.27

require golang.org/x/text v0.43.0
