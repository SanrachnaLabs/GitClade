// @ts-check
import { defineConfig } from 'astro/config';
import starlight from '@astrojs/starlight';

const base = '/GitClade';

// Pages link to each other as /guides/forks/. The site lives under a sub-path,
// so put that sub-path in front of every such link.
function prefixLinks() {
	const walk = (node, newTab) => {
		const href = node.properties?.href;
		if (typeof href === 'string' && href.startsWith('/') && !href.startsWith('//')) node.properties.href = base + href;
		// The list of other projects opens them in a new tab.
		if (newTab && typeof href === 'string' && href.startsWith('https://')) Object.assign(node.properties, { target: '_blank', rel: 'noopener' });
		node.children?.forEach((child) => walk(child, newTab));
	};
	return (tree, file) => walk(tree, String(file.path).endsWith('start/app-builders.md'));
}

// https://astro.build/config
export default defineConfig({
	site: 'https://sanrachnalabs.github.io',
	base,
	markdown: { rehypePlugins: [prefixLinks] },
	devToolbar: { enabled: false },
	integrations: [
		starlight({
			title: 'GitClade',
			customCss: ['./src/styles/docs.css'],
			components: {
				PageTitle: './src/components/PageTitle.astro',
				Hero: './src/components/Hero.astro',
				MarkdownContent: './src/components/MarkdownContent.astro',
			},
			description:
				'Documentation for GitClade and its command-line tool, clade: many small apps in one Git repository, each with its own history.',
			favicon: '/favicon.svg',
			social: [
				{
					icon: 'github',
					label: 'GitHub',
					href: 'https://github.com/SanrachnaLabs/GitClade',
				},
			],
			sidebar: [
				{
					label: 'Start here',
					items: [
						{ label: 'Install', slug: 'start/install' },
						{ label: 'Prompts for your AI agent', slug: 'start/prompts' },
						{ label: 'Make your first commit', slug: 'start/quick-start' },
						{ label: 'Run many agents on one repo', slug: 'start/many-agents' },
						{ label: 'How GitClade works', slug: 'start/plain-words' },
						{ label: 'Open-source app builders', slug: 'start/app-builders' },
					],
				},
				{
					label: 'Concepts',
					items: [
						{ label: 'The store and projects', slug: 'concepts/store-and-projects' },
						{ label: 'History and safety', slug: 'concepts/history-and-safety' },
						{ label: 'Templates and forks', slug: 'concepts/templates-and-forks' },
						{ label: 'Owned files and emancipation', slug: 'concepts/owned-files-and-emancipation' },
						{ label: 'Actors and trailers', slug: 'concepts/actors-and-trailers' },
						{ label: 'Agents and concurrency', slug: 'concepts/agents-and-concurrency' },
						{ label: 'Design explainers', slug: 'concepts/explainers' },
					],
				},
				{
					label: 'Guides',
					items: [
						{ label: 'Create and merge a branch', slug: 'guides/branches-and-merges' },
						{ label: 'Fork two apps from a template', slug: 'guides/forks' },
						{ label: 'Update one app from its template', slug: 'guides/taking-updates' },
						{ label: 'Roll out a template fix', slug: 'guides/rollouts' },
						{ label: 'Leaving and rejoining', slug: 'guides/leaving-and-rejoining' },
						{ label: 'Clone one app with plain Git', slug: 'guides/plain-git' },
						{ label: 'Serve projects over HTTPS', slug: 'guides/serving' },
						{ label: 'Getting apps out', slug: 'guides/getting-apps-out' },
						{ label: 'Maintenance', slug: 'guides/maintenance' },
					],
				},
				{
					label: 'Reference',
					items: [
						{ label: 'Global flags', slug: 'reference/global-flags' },
						{
							label: 'Commands',
							items: [
								{ label: 'Store commands', slug: 'reference/commands/store' },
								{ label: 'Project commands', slug: 'reference/commands/projects' },
								{ label: 'Branch commands', slug: 'reference/commands/branches' },
								{ label: 'Version commands', slug: 'reference/commands/versions' },
							],
						},
						{ label: 'Errors', slug: 'reference/errors' },
						{ label: 'JSON output', slug: 'reference/json-output' },
						{ label: 'Exit codes', slug: 'reference/exit-codes' },
						{ label: 'Names and revisions', slug: 'reference/names-and-revisions' },
						{ label: 'Storage layout', slug: 'reference/storage-layout' },
						{ label: 'Environment variables', slug: 'reference/environment' },
					],
				},
				{
					label: 'Project',
					items: [
						{ label: 'Roadmap', slug: 'project/roadmap' },
						{ label: 'FAQ', slug: 'project/faq' },
						{ label: 'How it is tested', slug: 'project/testing' },
						{ label: 'Repository architecture', slug: 'project/architecture' },
						{ label: 'Build from source', slug: 'project/contributing' },
						{ label: 'Known issues', slug: 'project/known-issues' },
					],
				},
			],
		}),
	],
});
