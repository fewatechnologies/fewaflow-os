package main
import (
  "fmt"; "os"; "path/filepath"
  "github.com/fewatechnologies/fewaflow-os/internal/replay"
)
func main(){
  home,_ := os.UserHomeDir()
  globs := []string{filepath.Join(home,".claude","projects","*","*.jsonl")}
  n, err := replay.BuildCorpus(globs, "testdata/corpus/sample.jsonl", 8000)
  if err != nil { fmt.Fprintln(os.Stderr, err); os.Exit(1) }
  fmt.Printf("corpus: %d tool calls written\n", n)
}
