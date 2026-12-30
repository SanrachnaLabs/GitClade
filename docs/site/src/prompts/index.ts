// Ready-made prompts for AI agents. The text of each is in <id>.txt.
// `page` is the page that shows the prompt at its top; /start/prompts/ shows all.
const texts = import.meta.glob<string>('./*.txt', { query: '?raw', import: 'default', eager: true });

const about = {
	install: { page: 'start/install', does: 'Installs clade and checks that it works.' },
	'first-commit': { page: 'start/quick-start', does: 'Walks you through a first commit in a throwaway store.' },
	'app-builder': { page: 'start/many-agents', does: 'Plans how to add clade to your app builder, then does it once you agree.' },
	'agent-rules': { page: 'concepts/agents-and-concurrency', does: 'Rules for each agent that commits to your store. Put them in its system prompt or AGENTS.md.' },
	template: { page: 'guides/forks', does: 'Creates new apps from one of your templates.' },
	rollout: { page: 'guides/rollouts', does: 'Previews a template fix, waits for your OK, then sends it to every app.' },
	serve: { page: 'guides/serving', does: 'Sets up the server and one token for each agent.' },
};

export type PromptId = keyof typeof about;

export function prompt(id: PromptId) {
	const text = texts[`./${id}.txt`];
	if (!text) throw new Error(`No prompt text for "${id}"`);
	return { ...about[id], text: text.trim() };
}

export const promptFor = (page: string) => (Object.keys(about) as PromptId[]).find((id) => about[id].page === page);
