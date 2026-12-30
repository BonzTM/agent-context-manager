package privacy

import "strings"

// setterExpression finds commands that store a value under a name.
const setterExpression = boundary + `(?:setx|setenv|set[ \t]+-[a-zA-Z-]+|(?:config(?:ure)?|env)[ \t]+(?:set|add)|(?:secrets?|variable)[ \t]+(?:set|add|create)|put-parameter|(?:create|put|update)-secret(?:-value)?|SetEnvironmentVariable\(|(?:ENV|set)[ \t]+)`

// valueOptions carry the value of a stored secret as their argument.
var valueOptions = map[string]bool{
	"--body": true, "-b": true, "--value": true, "--secret-value": true, "--secret-string": true, "--data": true,
}

// deploymentTargets can stand between a name and its value: vercel env add NAME production.
var deploymentTargets = map[string]bool{"production": true, "preview": true, "development": true}

// setterValues redacts the value in setx NAME value and gh secret set NAME --body
// value. It reads the words of the command, because options can stand anywhere.
func (r *redactor) setterValues(value string) string {
	if !r.enabled(classCredential) || !containsAny(value, []string{"set", "add", "create", "put-", "update-secret", "ENV ", "EnvironmentVariable"}) {
		return value
	}
	output := splicer{source: value}
	read := 0 // the words up to here belong to a command that was read
	for _, match := range r.detectors.setter.FindAllStringIndex(value, -1) {
		if match[1] < read {
			continue
		}
		verb := value[match[0]:match[1]]
		plain := strings.HasSuffix(verb, " ") || strings.HasSuffix(verb, "\t") // set NAME value
		found, end, ok := setterValue(value, match[1], strings.Contains(verb, "secret") || strings.Contains(verb, "parameter"))
		if ok && (!plain || (found.key == strings.ToUpper(found.key) && !strings.HasPrefix(value[found.start:], "="))) {
			r.replaceValue(&output, found)
		}
		read = end
	}
	return output.result()
}

// setterValue returns the value that a command stores and where reading stopped.
// secret is true when the
// command itself says that the value is one, so that the name does not matter.
func setterValue(value string, index int, secret bool) (found assignment, end int, ok bool) {
	named := assignment{key: "secret", kind: keyStrong, form: valueForm{env: true}}
	haveName := secret
	var positional assignment
	havePositional, nameSeen := false, false
	for {
		word, ok := nextWord(value, index)
		if !ok {
			return positional, max(index, positional.end), havePositional
		}
		text := value[word.start:word.end]
		index = word.end
		if run, _, quoted := openingQuote(value, index); word.form.quoted && quoted {
			index += run + 1
		}
		option, attached, joined := strings.Cut(text, "=")
		switch {
		case valueOptions[option] && haveName && attached != "":
			named.start, named.end = word.end-len(attached), word.end
			return named, named.end, true
		case valueOptions[option] && haveName:
			argument, ok := nextWord(value, index)
			argument.key, argument.kind, argument.form.env = named.key, named.kind, true
			return argument, max(index, argument.end), ok
		case isOption(text):
			if joined && attached == "" { // --env="prod"
				if argument, found := nextWord(value, index); found {
					index = argument.end + len(value[argument.end:]) - len(strings.TrimLeft(value[argument.end:], "\\\"'"))
				}
			}
		case !nameSeen:
			if name := text[strings.LastIndexAny(text, "/:")+1:]; classifyKey(name) != keyNone {
				named.key, named.kind = name, classifyKey(name)
				haveName, nameSeen = true, true
			}
		case !havePositional || deploymentTargets[value[positional.start:positional.end]]:
			word.key, word.kind, word.form.env = named.key, named.kind, true
			positional, havePositional = word, true
		}
	}
}

func isOption(word string) bool {
	return strings.HasPrefix(word, "-") || (len(word) == 2 && word[0] == '/')
}

// nextWord returns the next argument of the command line at index. ok is false at
// the end of the command.
func nextWord(value string, index int) (word assignment, ok bool) {
	for index < len(value) && strings.IndexByte(" \t,", value[index]) >= 0 {
		index++
	}
	if index >= len(value) || strings.IndexByte("\r\n|;&)", value[index]) >= 0 {
		return word, false
	}
	if run, quote, quoted := openingQuote(value, index); quoted {
		word.form.quoted = true
		word.start = index + run + 1
		word.end = quotedEnd(value, word.start, quote, run)
		return word, true
	}
	word.start = index
	word.end = index + len(strings.TrimRight(value[index:wordEnd(value, index)], ",)"))
	return word, word.end > word.start
}
