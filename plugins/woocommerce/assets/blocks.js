( function () {
	const { createElement } = window.wp.element;
	const { decodeEntities } = window.wp.htmlEntities;
	const data = window.wc.wcSettings.getSetting( 'paymentgateway_data', {} );
	const text = ( s ) => decodeEntities( s || '' );
	const Content = () => createElement( 'p', null, text( data.description ) );
	window.wc.wcBlocksRegistry.registerPaymentMethod( {
		name: 'paymentgateway',
		label: createElement( 'span', null, text( data.title ) ),
		ariaLabel: text( data.title ),
		content: createElement( Content ),
		edit: createElement( Content ),
		placeOrderButtonLabel: text( data.button ),
		canMakePayment: () => true,
		supports: { features: [ 'products' ] },
	} );
} )();
